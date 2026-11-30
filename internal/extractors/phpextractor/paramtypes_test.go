package phpextractor

import (
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// TestParameterTypesAreTypeUses: a class a method or function takes as a parameter
// is named by it, when the repository declares the class. A FormRequest nothing
// else names is how a Laravel controller action asks the container to validate the
// request, and a union type names each of its classes. Builtins, self, the
// method's own class and a framework class it does not declare name nothing.
func TestParameterTypesAreTypeUses(t *testing.T) {
	src := `<?php
namespace App\Http\Controllers;

use App\Http\Requests\StoreOrderRequest;
use App\Models\Order;

class OrderController extends Controller
{
    public function store(StoreOrderRequest $request, \Illuminate\Http\Request $raw, ?Order $order, int $n, self $same, OrderController $own)
    {
        return $n;
    }

    public function either(Card|\Billing\Iban $method, array $opts = [], mixed $m = null, object $o = null, iterable $it = [], callable $c = null, parent $p = null, bool|float|string|null $s = null, ...$rest) {}
}

function helper(Support\Clock $clock): void {}
`
	ff := extractFileAST([]byte(src), "app/Http/Controllers/OrderController.php")
	bindParameterTypes(ff, map[string]bool{`App\Http\Controllers\OrderController`: true,
		`App\Http\Requests\StoreOrderRequest`: true, `App\Models\Order`: true, `App\Http\Controllers\Card`: true,
		`Billing\Iban`: true, `App\Http\Controllers\Support\Clock`: true})
	for _, f := range ff {
		if _, ok := f.Props[propParamTypes]; ok {
			t.Fatalf("%s keeps %s", f.Name, propParamTypes)
		}
	}
	wantTargets(t, "store names", relationsOf(t, ff, `App\Http\Controllers\OrderController::store`, facts.RelNames),
		`App\Http\Requests\StoreOrderRequest`, `App\Models\Order`)
	wantTargets(t, "either names", relationsOf(t, ff, `App\Http\Controllers\OrderController::either`, facts.RelNames),
		`App\Http\Controllers\Card`, `Billing\Iban`)
	wantTargets(t, "helper names", relationsOf(t, ff, `App\Http\Controllers\helper`, facts.RelNames),
		`App\Http\Controllers\Support\Clock`)
}

// TestPropertyAndReturnTypesAreTypeUses: a class names the classes its typed
// properties hold, and a method or function the classes it returns, as it does its
// parameters', when the repository declares them. A class the constructor takes is
// already injected, and a builtin, self, static, parent and the enclosing class name
// nothing.
func TestPropertyAndReturnTypesAreTypeUses(t *testing.T) {
	src := `<?php
namespace App;

use App\Models\Order;

class Holder extends Base
{
    public Card $card;
    private ?Order $order = null, $second;
    protected static Card|\Billing\Iban|null $method;
    private readonly Countable&Named $both;
    private Injected $injected;
    private self $same;
    private Holder $own;
    private array|string|false $plain;
    private Vendor\Thing $vendor;

    public function __construct(private Promoted $p, Injected $injected) {}

    public function card(): Card {}
    public function order(): ?Order {}
    public function either(): Card|\Billing\Iban|null {}
    public function both(): Countable&Named {}
    public function fluent(): static {}
    public function same(): self {}
    public function base(): parent {}
    public function own(): Holder {}
    public function none(): void {}
    public function n(): int|false {}
    public function out(): Vendor\Thing {}
}

interface Factory { public function make(): Order; }

trait Keeps { private Card $kept; }

function helper(): Order {}
`
	ff := extractFileAST([]byte(src), "src/Holder.php")
	bindParameterTypes(ff, map[string]bool{`App\Holder`: true, `App\Base`: true, `App\Card`: true, `App\Models\Order`: true,
		`Billing\Iban`: true, `App\Countable`: true, `App\Named`: true, `App\Promoted`: true, `App\Injected`: true})
	for _, f := range ff {
		if _, ok := f.Props[propParamTypes]; ok {
			t.Fatalf("%s keeps %s", f.Name, propParamTypes)
		}
	}
	wantTargets(t, "class names", relationsOf(t, ff, `App\Holder`, facts.RelNames),
		`App\Card`, `App\Models\Order`, `Billing\Iban`, `App\Countable`, `App\Named`)
	wantTargets(t, "class injects", relationsOf(t, ff, `App\Holder`, facts.RelInjects), `App\Promoted`, `App\Injected`)
	for method, want := range map[string][]string{
		"card": {`App\Card`}, "order": {`App\Models\Order`}, "either": {`App\Card`, `Billing\Iban`},
		"both": {`App\Countable`, `App\Named`}, "fluent": nil, "same": nil, "base": nil, "own": nil,
		"none": nil, "n": nil, "out": nil, "__construct": nil,
	} {
		wantTargets(t, method+" names", relationsOf(t, ff, `App\Holder::`+method, facts.RelNames), want...)
	}
	wantTargets(t, "interface method names", relationsOf(t, ff, `App\Factory::make`, facts.RelNames), `App\Models\Order`)
	wantTargets(t, "trait names", relationsOf(t, ff, `App\Keeps`, facts.RelNames), `App\Card`)
	wantTargets(t, "helper names", relationsOf(t, ff, `App\helper`, facts.RelNames), `App\Models\Order`)
}
