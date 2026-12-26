package phpextractor

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// parent::m() runs the nearest ancestor's m, a trait's included, and never the calling
// class's own.
func TestParentCall_RunsTheAncestorsMethod(t *testing.T) {
	dir := t.TempDir()
	var files []string
	for name, src := range map[string]string{
		"Repo.php": `<?php
namespace App;
trait Logs {
    public function log(): void {}
    public function fromTrait(): void { parent::save([]); }
}
abstract class Root { public function deep(): int { return 1; } }
class Repo extends Root {
    use Logs;
    public function __construct() {}
    public function save(array $rows): int { return curl_exec($rows) ? 1 : 0; }
}
`,
		"AuditRepo.php": `<?php
namespace App\Audit;
use App\Repo;
class AuditRepo extends Repo {
    use \App\Logs;
    public function __construct() { parent::__construct(); }
    public function save(array $rows): int { return parent::save($rows); }
    public function flush(array $ids): void { foreach ($ids as $id) { parent::save([$id]); } }
    public function viaSelf(): int { return self::save([]); }
    public function deep(): int { return parent::deep(); }
    public function log(): void { parent::log(); }
    public function gone(): void { parent::gone(); }
}
class Outside extends \Vendor\Base {
    public function run(): void { parent::run(); }
    public function save(): void { parent::save(); }
}
`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
		files = append(files, name)
	}
	slices.Sort(files)
	ff, err := New().Extract(context.Background(), dir, files)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]facts.Fact{}
	for _, f := range ff {
		if f.Kind == facts.KindSymbol {
			byName[f.Name] = f
		}
		for _, p := range []string{facts.PropSuperCalls, facts.PropSuperBase, facts.PropSuperMixins} {
			if _, ok := f.Prop(p); ok {
				t.Errorf("%s keeps %s", f.Name, p)
			}
		}
	}
	for name, want := range map[string][]string{
		`App\Audit\AuditRepo::__construct`: {`App\Repo::__construct`},
		`App\Audit\AuditRepo::save`:        {`App\Repo::save`},
		`App\Audit\AuditRepo::flush`:       {`App\Repo::save`},
		`App\Audit\AuditRepo::viaSelf`:     {`App\Audit\AuditRepo::save`},
		`App\Audit\AuditRepo::deep`:        {`App\Root::deep`},
		`App\Audit\AuditRepo::log`:         {`App\Logs::log`},
		`App\Audit\AuditRepo::gone`:        nil,
		`App\Audit\Outside::run`:           nil,
		`App\Audit\Outside::save`:          nil,
		`App\Logs::fromTrait`:              nil,
	} {
		var got []string
		for _, r := range byName[name].Relations {
			if r.Kind == facts.RelCalls {
				got = append(got, r.Target)
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s calls %v, want %v", name, got, want)
		}
	}
	save, flush := byName[`App\Audit\AuditRepo::save`], byName[`App\Audit\AuditRepo::flush`]
	if !save.PropBool("performs_io") || save.PropBool("recursive_self") {
		t.Errorf("save does its parent's I/O and is no recursion; props: %v", save.Props)
	}
	if in := flush.PropStrings("calls_in_loop"); !slices.Equal(in, []string{`App\Repo::save`}) {
		t.Errorf("flush calls_in_loop = %v", in)
	}
	// Which class a trait's parent is, or what a class outside the repository declares,
	// is not known: the name stays, for a reader looking for unused methods.
	for name, want := range map[string][]string{
		`App\Logs::fromTrait`:       {"save"},
		`App\Audit\Outside::save`:   {"save"},
		`App\Audit\Outside::run`:    {"run"},
		`App\Audit\AuditRepo::save`: nil,
	} {
		f := byName[name]
		if got := f.PropStrings(facts.PropUnresolvedSuper); !slices.Equal(got, want) {
			t.Errorf("%s unresolved_super = %v, want %v", name, got, want)
		}
	}
}
