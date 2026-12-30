package imports

import (
	"strings"

	"github.com/enola-labs/enola/internal/facts"
)

// pythonIndex maps a top-level Python package to the repositories that install it. A
// Python import names a module by a dotted path (`corelib.models`), whose first part is
// the package and need not be the repository's label.
type pythonIndex map[string]map[string]bool

func pythonPackages(all []facts.Fact) pythonIndex {
	ix := pythonIndex{}
	for i := range all {
		f := &all[i]
		if f.Kind != facts.KindModule || f.Repo == "" {
			continue
		}
		name := f.PropString(facts.PropImportPackage)
		if name == "" {
			continue
		}
		if ix[name] == nil {
			ix[name] = map[string]bool{}
		}
		ix[name][f.Repo] = true
	}
	return ix
}

// provider is the one other repository that installs the package target starts with, ""
// when none or several do or the importer does itself.
func (ix pythonIndex) provider(importer, target string) string {
	top, _, _ := strings.Cut(target, ".")
	if len(ix[top]) != 1 || ix[top][importer] {
		return ""
	}
	for repo := range ix[top] {
		return repo
	}
	return ""
}
