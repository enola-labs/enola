package dartextractor

import (
	"slices"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

func TestDartTypeBehindAConditionalImportIsEachAlternative(t *testing.T) {
	alternative := "class Box { Box(); Box.named(); static void sm() {} void open() {} }\nmixin Mix {}\n"
	all := dartReviewFacts(t, map[string]string{
		"lib/io.dart":     alternative,
		"lib/web.dart":    alternative,
		"lib/one.dart":    "class Lone {}\nclass Half {}\n",
		"lib/two.dart":    "class Half {}\n",
		"lib/export.dart": "export 'io.dart' if (dart.library.html) 'web.dart';\n",
		"lib/a.dart": `import 'io.dart' if (dart.library.html) 'web.dart';
import 'one.dart' if (dart.library.html) 'two.dart';
class Sub extends Box with Mix {}
class Holder { Holder(Box box); }
Object make() => Box();
Object lone() => Lone();
Object half(Object o) => Half();
`,
		"lib/b.dart": `import 'io.dart' if (dart.library.html) 'web.dart' as p;
class Sub2 extends p.Box { Sub2(p.Box box); }
Object make2() => p.Box();
`,
		"lib/c.dart":      "import 'deep.dart';\nclass Sub3 extends Box {}\n",
		"lib/deep.dart":   "export 'deeper.dart' show Box;\nexport 'a.dart' show Sub;\n",
		"lib/deeper.dart": "export 'export.dart';\n",
		"lib/d.dart":      "import 'io.dart';\nimport 'web.dart';\nclass Sub4 extends Box {}\n",
		"lib/e.dart":      "import 'io.dart' if (dart.library.html) 'web.dart';\nclass Box {}\nclass Sub5 extends Box {}\n",
	})
	both := []string{"lib/io.Box", "lib/web.Box"}
	for _, c := range []struct {
		name, kind string
		targets    []string
	}{
		{"lib.Sub", facts.RelImplements, []string{"lib/io.Box", "lib/web.Box", "lib/io.Mix", "lib/web.Mix"}},
		{"lib.Holder.Holder", facts.RelInjects, both},
		{"lib.make", facts.RelInstantiates, both},
		{"lib.half", facts.RelInstantiates, []string{"lib/one.Half", "lib/two.Half"}},
		{"lib.Sub2", facts.RelImplements, both},
		{"lib.Sub2.Sub2", facts.RelInjects, both},
		{"lib.make2", facts.RelInstantiates, both},
		{"lib.Sub3", facts.RelImplements, both},
		{"lib.Sub5", facts.RelImplements, []string{"lib/e.Box"}},
	} {
		f := findFact(all, facts.KindSymbol, c.name)
		var got []string
		for _, rel := range f.Relations {
			if rel.Kind == c.kind {
				got = append(got, rel.Target)
			}
		}
		slices.Sort(got)
		slices.Sort(c.targets)
		if !slices.Equal(got, c.targets) {
			t.Errorf("%s %s %v, want %v", c.name, c.kind, got, c.targets)
		}
	}
	// Two plain imports of one name are a conflict, not alternatives.
	if f := findFact(all, facts.KindSymbol, "lib.Sub4"); hasRelation(f, facts.RelImplements, "lib/io.Box") || hasRelation(f, facts.RelImplements, "lib/web.Box") {
		t.Errorf("Sub4: %+v", f)
	}
	// One alternative alone declares Lone, and it stays what an unconditional lookup gives.
	if f := findFact(all, facts.KindSymbol, "lib.lone"); !hasRelation(f, facts.RelInstantiates, "lib.Lone") {
		t.Errorf("lone: %+v", f)
	}
}
