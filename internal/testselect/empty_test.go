package testselect

import (
	"testing"

	"github.com/enola-labs/enola/internal/facts"
	"github.com/enola-labs/enola/internal/locate"
)

// A change that touched nothing but enola's own output is empty, which is not the
// same answer as a change no test reaches, though both select no package.
func TestSelect_EmptyChange(t *testing.T) {
	store := facts.NewStore()
	store.BuildGraph()
	for name, c := range map[string]struct {
		change Change
		empty  bool
	}{
		"nothing":           {Change{}, true},
		"only enola output": {Change{Files: []File{{Path: ".enola/facts.jsonl"}, {Path: "svc/.enola/run.json"}}}, true},
		"a file":            {Change{Files: []File{{Path: "README.md"}}}, false},
		"a symbol":          {Change{Symbols: []locate.Symbol{{Name: "p.F", File: "p/f.go"}}}, false},
		"a removed symbol":  {Change{Gone: []locate.Symbol{{Name: "p.G", File: "p/g.go"}}}, false},
		"output and a file": {Change{Files: []File{{Path: ".enola/facts.jsonl"}, {Path: "p/f.go"}}}, false},
	} {
		if got := Select(store, c.change, Options{}).Empty; got != c.empty {
			t.Errorf("%s: Empty = %v, want %v", name, got, c.empty)
		}
	}
}
