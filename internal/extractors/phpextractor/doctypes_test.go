package phpextractor

import "testing"

const docModels = `<?php
namespace App\Models;
use Illuminate\Database\Eloquent\Model;
class User extends Model {
    public function posts() { return $this->hasMany(Post::class); }
    public function notify() { return 1; }
}
class Post extends Model {
    public function author() { return $this->belongsTo(User::class); }
}
`

// TestDocblockParamTypesAnUntypedParameter: a docblock `@param` naming one class
// types an untyped parameter of a method or a function with no caller, so a relation
// read and a call on it bind. A union, an array form, a scalar, a parameter the
// body assigns and a tag naming another parameter type nothing.
func TestDocblockParamTypesAnUntypedParameter(t *testing.T) {
	src := `<?php
namespace App\Services;
use App\Models\User;
use App\Models\Post;
class Feed {
    /**
     * @param User $u the reader
     */
    public function read($u) { return [$u->posts, $u->notify()]; }
    /** @param ?\App\Models\User|null $u */
    public function nullable($u = null) { return $u->posts; }
    /** @param User|Post $u */
    public function union($u) { return $u->posts; }
    /** @param User[] $u */
    public function many($u) { return $u->posts; }
    /** @param string $u */
    public function scalar($u) { return $u->posts; }
    /** @param User $u */
    public function assigned($u) { $u = $u->fresh(); return $u->posts; }
    /** @param User $other */
    public function other($u) { return $u->posts; }
}
/** @param User $u */
function helper($u) { return $u->posts; }
`
	for _, name := range []string{`App\Services\Feed::read`, `App\Services\Feed::nullable`, `App\Services\helper`} {
		got := boundCalls(t, name, docModels, src)
		wantRelationCalls(t, got, []string{`App\Models\User::posts`}, nil)
	}
	wantRelationCalls(t, boundCalls(t, `App\Services\Feed::read`, docModels, src), []string{`App\Models\User::notify`}, nil)
	for _, m := range []string{"union", "many", "scalar", "assigned", "other"} {
		got := boundCalls(t, `App\Services\Feed::`+m, docModels, src)
		wantRelationCalls(t, got, nil, []string{`App\Models\User::posts`, `App\Models\Post::posts`})
	}
}

// TestPropertyTypedByDocblockOrItsOnlyAssignment: an untyped property is the class
// its `@var` names, or for a private property of a class the one class every write
// to it in the class assigns, an object created or a typed parameter. A property
// written two classes, written an element or a value of unknown type, or one other
// code may write (protected, public) is untyped, and a `@var` the class contradicts
// by assigning another class is dropped.
func TestPropertyTypedByDocblockOrItsOnlyAssignment(t *testing.T) {
	src := `<?php
namespace App\Services;
use App\Models\User;
use App\Models\Post;
class Feed {
    /** @var User */
    protected $documented;
    /** @var Post */
    protected $drifted;
    private $created = null;
    private $passed;
    private $two;
    private $element;
    private $unknown;
    protected $open;
    public function __construct($x) {
        $this->created = new User();
        $this->two = new User();
        $this->element = new User();
        $this->unknown = $x;
        $this->open = new User();
    }
    public function setPassed(User $u) { $this->passed = $u; $this->drifted = $u; }
    public function reset() { $this->created = null; $this->two = new Post(); $this->element[] = 1; }
    public function documented() { return $this->documented->notify(); }
    public function created() { return $this->created->notify(); }
    public function passed() { return $this->passed->posts; }
    public function two() { return $this->two->notify(); }
    public function element() { return $this->element->notify(); }
    public function unknown() { return $this->unknown->notify(); }
    public function open() { return $this->open->notify(); }
    public function drifted() { return $this->drifted->author; }
}
`
	wantRelationCalls(t, boundCalls(t, `App\Services\Feed::documented`, docModels, src), []string{`App\Models\User::notify`}, nil)
	wantRelationCalls(t, boundCalls(t, `App\Services\Feed::created`, docModels, src), []string{`App\Models\User::notify`}, nil)
	wantRelationCalls(t, boundCalls(t, `App\Services\Feed::passed`, docModels, src), []string{`App\Models\User::posts`}, nil)
	for _, m := range []string{"two", "element", "unknown", "open"} {
		wantRelationCalls(t, boundCalls(t, `App\Services\Feed::`+m, docModels, src), nil, []string{`App\Models\User::notify`})
	}
	wantRelationCalls(t, boundCalls(t, `App\Services\Feed::drifted`, docModels, src), nil, []string{`App\Models\Post::author`})
}

// TestStringCallablesAreCalls: a class-constant array names the method it calls
// wherever it is written, a string only as the callable argument of a PHP function
// that calls it, and either binds to a declared method or function only. A string
// callable is a call site of unknown arguments, so it leaves the method's untyped
// parameter untyped.
func TestStringCallablesAreCalls(t *testing.T) {
	lib := `<?php
namespace App\Support;
class Misc {
    public static function silence($n, $s) { return true; }
    public static function byDate($a, $b) { return 0; }
}
function helper($x) { return $x; }
`
	src := `<?php
namespace App\Services;
use App\Support\Misc;
use App\Models\User;
class Feed {
    public function run(array $rows) {
        set_error_handler([Misc::class, 'silence']);
        usort($rows, 'App\Support\Misc::byDate');
        array_map('App\Support\helper', $rows);
        $this->dispatch('App\Support\Misc::other', [Misc::class, 'missing']);
        return array_filter($rows, [self::class, 'keep']);
    }
    public static function keep($r) { return true; }
    public function event() { return $this->dispatch('App\Support\Misc::silence'); }
    public function typed(User $u) { return $this->m($u); }
    public function untyped() { return call_user_func('App\Services\Feed::m', 1); }
    public static function m($x) { return $x->posts; }
}
`
	got := boundCalls(t, `App\Services\Feed::run`, docModels, lib, src)
	wantRelationCalls(t, got, []string{`App\Support\Misc::silence`, `App\Support\Misc::byDate`, `App\Support\helper`, `App\Services\Feed::keep`},
		[]string{`App\Support\Misc::other`, `App\Support\Misc::missing`})
	wantRelationCalls(t, boundCalls(t, `App\Services\Feed::event`, docModels, lib, src), nil, []string{`App\Support\Misc::silence`})
	wantRelationCalls(t, boundCalls(t, `App\Services\Feed::untyped`, docModels, lib, src), []string{`App\Services\Feed::m`}, nil)
	wantRelationCalls(t, boundCalls(t, `App\Services\Feed::m`, docModels, lib, src), nil, []string{`App\Models\User::posts`})
}
