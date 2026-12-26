package orphans

import (
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// A call to the parent's method that bound to none keeps every method of that name, and
// a method calling its own name that way is run by the parent it overrides.
func TestUnresolvedSuperKeepsTheNameAndTheOverride(t *testing.T) {
	st := facts.NewStore()
	for name, supers := range map[string][]string{
		`App\Job::configure`:  {"configure"},
		`App\Job::flush`:      {"save"},
		`App\Base::save`:      nil,
		`App\Base::leftovers`: nil,
	} {
		f := facts.Fact{Kind: facts.KindSymbol, Name: name, File: "src/a.php",
			Props: map[string]any{"symbol_kind": facts.SymbolMethod, "language": "php", "exported": true}}
		f.AddPropStrings(facts.PropUnresolvedSuper, supers...)
		st.Add(f)
	}
	st.BuildGraph()
	got := map[string]bool{}
	for _, o := range Detect(st) {
		got[o.Name] = true
	}
	for name, want := range map[string]bool{
		`App\Job::configure`: false, `App\Job::flush`: true, `App\Base::save`: false, `App\Base::leftovers`: true,
	} {
		if got[name] != want {
			t.Errorf("%s reported = %v, want %v", name, got[name], want)
		}
	}
}
