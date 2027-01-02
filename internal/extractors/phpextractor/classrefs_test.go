package phpextractor

import (
	"context"
	"sort"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// relationsOf returns the targets of one relation kind on the named symbol.
func relationsOf(t *testing.T, ff []facts.Fact, name, kind string) []string {
	t.Helper()
	for _, f := range ff {
		if f.Kind != facts.KindSymbol || f.Name != name {
			continue
		}
		var out []string
		for _, rel := range f.Relations {
			if rel.Kind == kind {
				out = append(out, rel.Target)
			}
		}
		sort.Strings(out)
		return out
	}
	t.Fatalf("no symbol %s", name)
	return nil
}

func wantTargets(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	sort.Strings(want)
	if len(got) != len(want) {
		t.Fatalf("%s = %q, want %q", what, got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("%s = %q, want %q", what, got, want)
		}
	}
}

// TestClassReferencesResolveLikePHP: a class name no import covers is relative to
// the namespace it is written in, for a parent, an interface, a trait, a static
// call and a `new`.
func TestClassReferencesResolveLikePHP(t *testing.T) {
	src := `<?php
namespace App\Http\Controllers;

use App\Contracts\Auditable;
use Vendor\Support\Macroable;

class OrderController extends Controller implements Auditable, Responds
{
    use Macroable, LogsActivity;

    public function store($class)
    {
        Helper::run();
        \Globals::boot();
        parent::store($class);
        self::make();
        $class::make();
        return new Presenter(new \DateTime());
    }
}
`
	ff := extractFileAST([]byte(src), "app/Http/Controllers/OrderController.php")
	const class = `App\Http\Controllers\OrderController`
	wantTargets(t, "implements", relationsOf(t, ff, class, facts.RelImplements),
		`App\Http\Controllers\Controller`, `App\Contracts\Auditable`, `App\Http\Controllers\Responds`,
		`Vendor\Support\Macroable`, `App\Http\Controllers\LogsActivity`)
	// parent::store() is Controller's, which another file declares: no edge here.
	wantTargets(t, "calls", relationsOf(t, ff, class+"::store", facts.RelCalls),
		`App\Http\Controllers\Helper::run`, `Globals::boot`,
		class+"::make", `$class::make`)
	wantTargets(t, "instantiates", relationsOf(t, ff, class+"::store", facts.RelInstantiates),
		`App\Http\Controllers\Presenter`, `DateTime`)
}

// TestGlobalNamespaceClassReferencesStayBare: with no namespace there is nothing to
// place a name under.
func TestGlobalNamespaceClassReferencesStayBare(t *testing.T) {
	src := `<?php
class Legacy extends Base { public function run() { Helper::go(); } }
`
	ff := extractFileAST([]byte(src), "lib/Legacy.php")
	wantTargets(t, "implements", relationsOf(t, ff, "Legacy", facts.RelImplements), "Base")
	wantTargets(t, "calls", relationsOf(t, ff, "Legacy::run", facts.RelCalls), "Helper::go")
}

// TestConstructorParametersAreInjected: each class a constructor takes is a
// dependency of the class, promoted or not, once.
func TestConstructorParametersAreInjected(t *testing.T) {
	src := `<?php
namespace App\Services;

use App\Repositories\OrderRepository;

class OrderService
{
    public function __construct(
        private OrderRepository $orders,
        ?PartnerGateway $gateway,
        OrderRepository $again,
        int $retries,
        self $parent,
        Clock|Timer $either,
    ) {
    }

    public function place(Mailer $mailer) {}
}

class Plain {}
`
	ff := extractFileAST([]byte(src), "app/Services/OrderService.php")
	wantTargets(t, "injects", relationsOf(t, ff, `App\Services\OrderService`, facts.RelInjects),
		`App\Repositories\OrderRepository`, `App\Services\PartnerGateway`)
	wantTargets(t, "injects", relationsOf(t, ff, `App\Services\Plain`, facts.RelInjects))
}

// TestNamedClassesAreReferences: a class named without being called is a reference
// from the method, from the class for what its body states outside a method, and
// from the file for what no declaration owns.
func TestNamedClassesAreReferences(t *testing.T) {
	src := `<?php
namespace App\Providers;

use App\Contracts\Storage;
use App\Enums\Status;
use App\Services\SftpStorage;

return_early();
$drivers = ['sftp' => SftpStorage::class, 'local' => \App\Services\LocalStorage::class];

class StorageProvider
{
    protected $listen = [Booted::class => [WarmCache::class]];
    const DEFAULT = Status::Active;

    public function register($app, $dynamic)
    {
        $app->bind(Storage::class, SftpStorage::class);
        if ($app->status === Status::Active || Config::$debug) {
            return self::class . static::class . $dynamic::class . StorageProvider::DEFAULT;
        }
    }
}
`
	ff := extractFileAST([]byte(src), "app/Providers/StorageProvider.php")
	const class = `App\Providers\StorageProvider`
	wantTargets(t, "method names", relationsOf(t, ff, class+"::register", facts.RelNames),
		`App\Contracts\Storage`, `App\Services\SftpStorage`, `App\Enums\Status`, `App\Providers\Config`)
	wantTargets(t, "class names", relationsOf(t, ff, class, facts.RelNames),
		`App\Providers\Booted`, `App\Providers\WarmCache`, `App\Enums\Status`)

	var fileRefs []string
	for _, f := range ff {
		if f.Kind != facts.KindFileRef {
			continue
		}
		if f.Name != "app/Providers/StorageProvider.php" {
			t.Errorf("file reference fact is named %q, want the file", f.Name)
		}
		for _, rel := range f.Relations {
			if rel.Kind == facts.RelNames {
				fileRefs = append(fileRefs, rel.Target)
			}
		}
	}
	sort.Strings(fileRefs)
	wantTargets(t, "file names", fileRefs, `App\Services\SftpStorage`, `App\Services\LocalStorage`)
}

// TestFileWithoutFileScopeNamesEmitsNoFileReference: most files are one class.
func TestFileWithoutFileScopeNamesEmitsNoFileReference(t *testing.T) {
	ff := extractFileAST([]byte("<?php\nnamespace App;\nclass A { public function f() { return B::class; } }\n"), "app/A.php")
	for _, f := range ff {
		if f.Kind == facts.KindFileRef {
			t.Errorf("unexpected file reference fact: %+v", f)
		}
	}
}

// TestFileScopeCodeRecordsConstructionsAndCalls: an extension file returning
// extender objects, or a bootstrap script calling a static factory, uses what it
// constructs and calls. A method called on an object of unknown type is not
// recorded, and code inside a declaration stays with that declaration.
func TestFileScopeCodeRecordsConstructionsAndCalls(t *testing.T) {
	src := `<?php
namespace Acme\Audit;

use Acme\Extend;

Search\Gambits::register('actor', 'actor:guest');
boot_helpers();

return [
    (new Extend\Frontend('forum'))
        ->js(__DIR__.'/js/dist/forum.js')
        ->listen(Posted::class, function ($e) { return Formatter::format($e); }),
    (new Audit())->using(new Integration\CoreSettings()),
    new class extends Extend\Base { public function run() { return new Hidden(); } },
];

function helper() { return new Unseen(); }
`
	ff := extractFileAST([]byte(src), "extend.php")
	wantTargets(t, "instantiates", fileRefTargets(ff, "extend.php", facts.RelInstantiates),
		`Acme\Audit\Audit`, `Acme\Audit\Integration\CoreSettings`, `Acme\Extend\Frontend`)
	wantTargets(t, "calls", fileRefTargets(ff, "extend.php", facts.RelCalls),
		`Acme\Audit\Formatter::format`, `Acme\Audit\Search\Gambits::register`)
	wantTargets(t, "names", fileRefTargets(ff, "extend.php", facts.RelNames), `Acme\Audit\Posted`)
}

// TestFileScopeMethodCallBindsByTheVariablesType: top-level code calls the methods
// of what its variables hold. A function, a method and a closure keep their own
// variables, a variable of unknown type names nothing, and a file left with no
// relation has no fact.
func TestFileScopeMethodCallBindsByTheVariablesType(t *testing.T) {
	dir := writeRepo(t, map[string]string{
		"Report.php": `<?php
namespace App;
class Report {
  public static function make(): Report { return new Report(); }
  public function totals(): int { return 1; }
  public function days(): int { return 7; }
  public function chained(): int { return 2; }
  public function inner(): int { return 3; }
  public function leaked(): int { return 4; }
}
`,
		"page.php": `<?php
$report = App\Report::make();
$report->totals();
$built = new App\Report();
$built->days();
(new App\Report())->chained();

function render() {
  $local = new App\Report();
  $local->inner();
  $report->leaked();
}
trait Prints {
  public function show() { $printed = new App\Report(); }
}
$show = function ($built) { $held = new App\Report(); $built->leaked(); $report->leaked(); };

$local->leaked();
$printed->leaked();
$held->leaked();
$unknown->leaked();
`,
		"unknown.php": "<?php\n$n = 1;\n$unknown->totals();\n",
		"vendor.php":  "<?php\n$name = function (Vendor\\Row $row) { return $row->name(); };\n",
	})
	ff, err := New().Extract(context.Background(), dir, []string{"Report.php", "page.php", "unknown.php", "vendor.php"})
	if err != nil {
		t.Fatal(err)
	}
	wantTargets(t, "file calls", fileRefTargets(ff, "page.php", facts.RelCalls),
		`App\Report::make`, `App\Report::totals`, `App\Report::days`, `App\Report::chained`)
	wantTargets(t, "render calls", relationsOf(t, ff, "render", facts.RelCalls),
		"inner", "leaked", `App\Report::inner`)
	for _, f := range ff {
		if f.Kind != facts.KindFileRef {
			continue
		}
		if f.Name != "page.php" {
			t.Errorf("unexpected file reference: %+v", f)
		}
		if _, left := f.Props[propReceiverCalls]; left {
			t.Errorf("%s keeps the pending receiver calls prop", f.Name)
		}
	}
}

// TestFileScopeLoopVariableIgnoresClosureParameters: a closure's parameter type is
// not that of a top-level loop variable sharing its name.
func TestFileScopeLoopVariableIgnoresClosureParameters(t *testing.T) {
	for _, closure := range []string{"fn(Report $x) => 1", "function (Report $x) { return 1; }"} {
		ff := extractFileAST([]byte("<?php\nclass Report { public function totals() {} }\n$f = "+closure+
			";\nforeach ($unknown as $x) { $x->totals(); }\n"), "page.php")
		bindReceiverCalls(ff, bindRelationReads(ff))
		wantTargets(t, closure, fileRefTargets(ff, "page.php", facts.RelCalls))
	}
}

// TestFileScopeCodeResolvesInItsBracketedNamespace: top-level code names classes in
// the namespace block it is written in, and a variable outlives that block.
func TestFileScopeCodeResolvesInItsBracketedNamespace(t *testing.T) {
	ff := extractFileAST([]byte(`<?php
namespace App {
  class Report { public function totals() {} public function days() {} }
  $x = new Report();
  $x->totals();
  $name = Report::class;
}
namespace {
  class Report { public function totals() {} public function days() {} public function plain() {} }
  $x->days();
  (new Report())->plain();
}
`), "page.php")
	bindReceiverCalls(ff, bindRelationReads(ff))
	wantTargets(t, "calls", fileRefTargets(ff, "page.php", facts.RelCalls),
		`App\Report::totals`, `App\Report::days`, `Report::plain`)
	wantTargets(t, "instantiates", fileRefTargets(ff, "page.php", facts.RelInstantiates), `App\Report`, `Report`)
	wantTargets(t, "names", fileRefTargets(ff, "page.php", facts.RelNames), `App\Report`)
}

// TestFileScopeImportsStayInTheirNamespace: a use statement names a class for the
// namespace it is written in, bracketed or not, from there on, and for no other.
func TestFileScopeImportsStayInTheirNamespace(t *testing.T) {
	for _, src := range []string{
		`<?php
namespace A { use Lib\First as Report; $x = new Report(); $x->totals(); }
namespace B { use Lib\Second as Report; $y = new Report(); $y->days(); }
namespace C { $z = new Report(); $z->plain(); }
namespace D { $early = new Report(); use Lib\First as Report; $early->late(); }
`,
		`<?php
namespace A; use Lib\First as Report; $x = new Report(); $x->totals();
namespace B; use Lib\Second as Report; $y = new Report(); $y->days();
namespace C; $z = new Report(); $z->plain();
namespace D; $early = new Report(); use Lib\First as Report; $early->late();
`,
	} {
		ff := append(extractFileAST([]byte(src), "page.php"), extractFileAST([]byte(`<?php
namespace Lib { class First { function totals() {} function late() {} } class Second { function days() {} } }
namespace C { class Report { function plain() {} } }
`), "lib.php")...)
		bindReceiverCalls(ff, bindRelationReads(ff))
		wantTargets(t, "calls", fileRefTargets(ff, "page.php", facts.RelCalls),
			`Lib\First::totals`, `Lib\Second::days`, `C\Report::plain`)
		wantTargets(t, "instantiates", fileRefTargets(ff, "page.php", facts.RelInstantiates),
			`Lib\First`, `Lib\Second`, `C\Report`, `D\Report`)
	}
	ff := extractFileAST([]byte(`<?php
$n = Report::class; $early = new Report(); use Lib\First as Report; $early->late();
`), "page.php")
	ff = append(ff, extractFileAST([]byte(`<?php namespace Lib; class First { function late() {} }`), "lib.php")...)
	bindReceiverCalls(ff, bindRelationReads(ff))
	wantTargets(t, "names", fileRefTargets(ff, "page.php", facts.RelNames), `Report`)
	wantTargets(t, "calls", fileRefTargets(ff, "page.php", facts.RelCalls))
	wantTargets(t, "instantiates", fileRefTargets(ff, "page.php", facts.RelInstantiates), `Report`)
}

// TestFileScopeFunctionCallBindsOnlyToADeclaredFunction: a helper the repository
// declares is called; a framework helper it does not declare (`config()`) records
// nothing, though a directory module carries the same name.
func TestFileScopeFunctionCallBindsOnlyToADeclaredFunction(t *testing.T) {
	ff := extractFileAST([]byte("<?php\nboot_helpers();\n$x = config('app.name');\nreturn ['k' => env('K')];\n"), "config/app.php")
	ff = append(ff, extractFileAST([]byte("<?php\nfunction boot_helpers() {}\n"), "app/helpers.php")...)
	ff = append(ff, facts.Fact{Kind: facts.KindModule, Name: "config", File: "config"})
	ff = bindFileScopeCalls(ff)
	wantTargets(t, "calls", fileRefTargets(ff, "config/app.php", facts.RelCalls), "boot_helpers")
	for _, f := range ff {
		if _, left := f.Props[propFileScopeCalls]; left {
			t.Errorf("%s keeps the pending calls prop", f.Name)
		}
	}
	// A file calling only helpers the repository does not declare keeps no reference.
	ff = bindFileScopeCalls(extractFileAST([]byte("<?php\nadd_action('init', 'x');\n"), "inc/hooks.php"))
	for _, f := range ff {
		if f.Kind == facts.KindFileRef {
			t.Errorf("unexpected empty file reference: %+v", f)
		}
	}
}
