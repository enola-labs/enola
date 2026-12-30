package inheritedcalls

import (
	"slices"
	"strings"

	"github.com/enola-labs/enola/internal/facts"
	"github.com/enola-labs/enola/internal/hierarchy"
)

// outside collects the calls that leave the repository through a base class imported
// from another one, as facts.PropOutsideMembers entries per calling fact. Only the
// python-imports binder can say whether a loaded repository declares the member.
type outside struct {
	ix *hierarchy.Index
	// bases lists, per type, the imported paths of its outside bases in declared order,
	// and path maps each as the declaration spells it to that path.
	bases   map[[2]string][]string
	path    map[[3]string]string
	entries map[[3]string][]string
}

// newOutside returns nil when no type has a base with a known import path.
func newOutside(fs []facts.Fact, ix *hierarchy.Index) *outside {
	o := &outside{ix: ix, bases: map[[2]string][]string{}, path: map[[3]string]string{}, entries: map[[3]string][]string{}}
	for i := range fs {
		f := &fs[i]
		if f.Kind != facts.KindSymbol || !ix.IsType(f.Repo, f.Name) {
			continue
		}
		var paths []string
		for _, s := range f.PropStrings(facts.PropOutsideRefs) {
			parts := strings.SplitN(s, " ", 3)
			if len(parts) < 2 || parts[0] != facts.RelImplements {
				continue
			}
			paths = append(paths, parts[1])
			for _, spelled := range parts[1:] {
				o.path[[3]string{f.Repo, f.Name, spelled}] = parts[1]
			}
		}
		if len(paths) == 0 {
			continue
		}
		var ordered []string
		for _, raw := range f.PropStrings(facts.PropBaseOrder) {
			if p := o.path[[3]string{f.Repo, f.Name, raw}]; p != "" {
				ordered = append(ordered, p)
			}
		}
		if len(ordered) != len(paths) {
			ordered = paths
		}
		o.bases[[2]string{f.Repo, f.Name}] = ordered
	}
	if len(o.bases) == 0 {
		return nil
	}
	return o
}

func factKey(f *facts.Fact) [3]string { return [3]string{f.Repo, f.Kind, f.Name} }

// self records a call to a member no type of the repository declares, made on typ.
// written is the target the call has until it is resolved, "" when it has none.
func (o *outside) self(f *facts.Fact, typ, member, written string) {
	var bases []string
	for _, t := range append([]string{typ}, o.ix.Ancestors(f.Repo, typ)...) {
		for _, b := range o.bases[[2]string{f.Repo, t}] {
			if !slices.Contains(bases, b) {
				bases = append(bases, b)
			}
		}
	}
	o.add(f, "self", member, written, bases)
}

// super records a super() call whose search reached a base outside the repository.
func (o *outside) super(f *facts.Fact, typ, member, spelled string) {
	for _, t := range append([]string{typ}, o.ix.Ancestors(f.Repo, typ)...) {
		if p := o.path[[3]string{f.Repo, t, spelled}]; p != "" {
			o.add(f, "super", member, "", []string{p})
			return
		}
	}
}

func (o *outside) add(f *facts.Fact, how, member, written string, bases []string) {
	if len(bases) == 0 {
		return
	}
	if written == "" {
		written = "-"
	}
	k := factKey(f)
	o.entries[k] = append(o.entries[k], strings.Join(append([]string{how, member, written}, bases...), " "))
}

// collect reads the calls on self and through a type that no type of the repository
// answers. The super() calls are added by superEdges.
func (o *outside) collect(fs []facts.Fact, dangling map[[2]string]bool) {
	for i := range fs {
		f := &fs[i]
		if owner, _ := hierarchy.SplitMember(f.Name); f.Kind == facts.KindSymbol && owner != "" && o.ix.IsType(f.Repo, owner) {
			for _, c := range f.PropStrings(facts.PropMemberCalls) {
				if strings.Contains(c, ".") {
					continue
				}
				if _, ok := o.ix.Lookup(f.Repo, owner, c); !ok {
					o.self(f, owner, c, "")
				}
			}
		}
		for _, r := range f.Relations {
			if r.Kind == facts.RelCalls && dangling[[2]string{f.Repo, r.Target}] {
				typ, member := hierarchy.SplitMember(r.Target)
				o.self(f, typ, member, r.Target)
			}
		}
	}
}

// write puts a fact's entries on it. One an earlier run left stands: the declared order of
// the bases, working data, was there to read only then.
func (o *outside) write(f *facts.Fact) {
	if o == nil || len(o.entries[factKey(f)]) == 0 {
		return
	}
	call := func(entry string) string { return strings.Join(strings.SplitN(entry, " ", 4)[:3], " ") }
	entries := slices.Clone(f.PropStrings(facts.PropOutsideMembers))
	have := map[string]bool{}
	for _, e := range entries {
		have[call(e)] = true
	}
	for _, e := range o.entries[factKey(f)] {
		if !have[call(e)] {
			have[call(e)] = true
			entries = append(entries, e)
		}
	}
	slices.Sort(entries)
	f.SetProp(facts.PropOutsideMembers, entries)
}
