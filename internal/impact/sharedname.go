package impact

import (
	"fmt"
	"strings"

	"github.com/enola-labs/enola/internal/facts"
)

// SharedNameNote says, for a target several symbols declare, that its dependents are
// those of all of them. Empty for a target with one declaration.
func SharedNameNote(decls []facts.Declaration) string {
	if len(decls) < 2 {
		return ""
	}
	locs := make([]string, 0, len(decls))
	for _, d := range decls {
		loc := fmt.Sprintf("%s:%d", d.File, d.Line)
		if d.SymbolKind != "" {
			loc = d.SymbolKind + " " + loc
		}
		locs = append(locs, loc)
	}
	return fmt.Sprintf("%d declarations share this name (%s); the graph holds them as one node, so the dependents below are those of all of them.", len(decls), strings.Join(locs, ", "))
}
