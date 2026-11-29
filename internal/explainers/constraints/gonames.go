package constraints

import (
	"strings"

	"github.com/enola-labs/enola/internal/facts"
	"github.com/enola-labs/enola/internal/intent"
)

// goNames lets a declaration written before Go packages were named by import path
// keep meaning what it meant. A name pattern, a to_name and an exemption's witness
// all spell Go names, and those written against a directory-named package
// ("internal/server.*", "pkg/a -> example.com/app/pkg/b -> pkg/b via imports") would
// otherwise match nothing after the rename, so an excused breach would fail a build
// on an upgrade that changed nothing in the code. Each is matched as written and in
// the directory form; a declaration written with import paths needs neither.
type goNames struct {
	// dirOf maps a Go package's import-path name to its repo-relative directory,
	// "." for a module root.
	dirOf map[string]string
	// byDir maps a directory to the packages living there, one per repository.
	byDir map[string][]string
}

func newGoNames(store *facts.Store) goNames {
	g := goNames{dirOf: map[string]string{}, byDir: map[string][]string{}}
	for _, m := range store.ByKind(facts.KindModule) {
		if !facts.IsGoPackage(m) || m.File == "" || m.File == m.Name {
			continue
		}
		dir := m.File
		if m.Repo != "" {
			dir = strings.TrimPrefix(dir, m.Repo+"/")
		}
		g.dirOf[m.Name] = dir
		g.byDir[dir] = append(g.byDir[dir], m.Name)
	}
	return g
}

// packageOf returns the renamed Go package a name is or is declared in, or "".
func (g goNames) packageOf(name string) string {
	if _, ok := g.dirOf[name]; ok {
		return name
	}
	for i := len(name) - 1; i > 0; i-- {
		if name[i] == '.' {
			if _, ok := g.dirOf[name[:i]]; ok {
				return name[:i]
			}
		}
	}
	return ""
}

// legacy returns name with its Go package written as its directory, the way names
// read before packages were named by import path ("example.com/app/internal/server.
// Server" is "internal/server.Server", "example.com/app.main" is "..main"), or "" for
// a name that is not under a renamed package.
func (g goNames) legacy(name string) string {
	pkg := g.packageOf(name)
	if pkg == "" {
		return ""
	}
	return g.dirOf[pkg] + name[len(pkg):]
}

// matchName reports whether name matches pattern as written or in its directory form.
func (g goNames) matchName(name, pattern string) bool {
	if intent.MatchBoundedName(name, pattern) {
		return true
	}
	l := g.legacy(name)
	return l != "" && intent.MatchBoundedName(l, pattern)
}

// sameWitness reports whether written, a witness as a declaration spells it, names the
// same breach as reported. They are compared word by word, because every rule form
// phrases its witness differently ("X -> Y via calls", "X is measured in C", "X reaches
// Y") and what they share is that a name is a word. A word matches as written or with
// its Go package in directory form, and a directory several repositories share matches
// neither, since the old spelling cannot say which was meant.
func (g goNames) sameWitness(written, reported string) bool {
	if written == reported {
		return true
	}
	if len(g.dirOf) == 0 {
		return false
	}
	w, r := strings.Split(written, " "), strings.Split(reported, " ")
	if len(w) != len(r) {
		return false
	}
	for i := range w {
		// A cycle's witness lists its members with commas.
		a, b := strings.TrimSuffix(w[i], ","), strings.TrimSuffix(r[i], ",")
		if a == b {
			continue
		}
		if pkg := g.packageOf(b); pkg == "" || len(g.byDir[g.dirOf[pkg]]) != 1 || g.legacy(b) != a {
			return false
		}
	}
	return true
}
