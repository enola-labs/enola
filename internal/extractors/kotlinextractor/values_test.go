package kotlinextractor

import (
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

var valueShapes = map[string]string{
	"src/main/kotlin/app/Svc.kt": `package app

class Svc : AutoCloseable {
    fun run(): Int = 1
    override fun close() {}
}

class Other { fun run(): Int = 2 }

open class Base { val inherited = Svc() }

class Holder : Base() {
    val inner = Svc()
    fun ownCompanion(): Int = DEFAULT.run()
    companion object { val DEFAULT = Svc() }
    private var cache: Svc? = null
    fun lazily(): Int { val c = this.cache ?: Svc().also { this.cache = it }; return c.run() }
    class Part { fun size(): Int = 1 }
    fun nested(parts: List<Part>): Int { val p = parts[0]; return p.size() }
}

enum class Mode(val n: Int) {
    FAST(1);
    val svc = Svc()
    fun go(): Int = n
}

val shared = Svc()
val SHARED: Svc = Svc()
val clash = Svc()
private val log = Svc()
`,
	"src/main/kotlin/app/Private.kt": `package app

private val log = Other()
fun ownLog(): Int = log.run()
`,
	"src/main/kotlin/api/Use.kt": `package api

import app.Holder
import app.Mode
import app.Other
import app.SHARED
import app.Svc
import app.clash
import app.shared

class Use(private val h: Holder, s: Svc?, private val all: List<Svc>) {
    private val s = s ?: Svc()
    private val clash = load()
    fun chain(): Int = h.inner.run()
    fun viaThis(): Int = this.h.inner.run()
    fun inherited(): Int = h.inherited.run()
    fun fallback(): Int = s.run()
    fun memberLoop() { for (a in all) { a.run() } }
    fun ownMember(): Int = clash.run()
}

fun construct(): Int = Svc().run()
fun cast(o: Any): Int = (o as Svc).run()
fun global(): Int = shared.run()
fun globalCaps(): Int = SHARED.run()
fun companion(): Int = Holder.DEFAULT.run()
fun entry(): Int = Mode.FAST.go()
fun entryMember(): Int = Mode.FAST.svc.run()
fun ifElse(x: Boolean): Int { val a = if (x) Svc() else { println(); Svc() }; return a.run() }
fun orReturn(s: Svc?) { val a = s ?: return; a.run() }
fun notNull(h: Holder?): Int = h!!.inner.run()
fun loop(xs: List<Svc>) { for (a in xs) { a.run() } }
fun useBlock() { Svc().use { r -> r.run() } }
fun letIt(s: Svc?) { s?.let { it.run() } }

fun mixed(x: Boolean): Int { val a = if (x) Svc() else Other(); return a.run() }
fun shadowParam(shared: Any): Int = shared.run()
fun shadowLocal(): Int { val shared = load(); return shared.run() }
fun shadowLambda(xs: Any) { xs.each { shared -> shared.run() } }
fun shadowPair() { val (shared, b) = load(); shared.run() }
fun shadowLoop(xs: Any) { for (shared in xs) { shared.run() } }
fun shadowNested() { val shared = load(); fun inner() { shared.run() } }
fun loopOfUnknown(a: Svc, xs: Any) { for (a in xs) { a.run() } }
fun afterLoop(a: Svc, xs: Any) { for (a in xs) { println(a) }; a.run() }
fun unknown(h: Holder): Int = h.nothing.run()
`,
}

func TestKotlinCallOnAValueOfPlainTypeIsAnEdge(t *testing.T) {
	ff := extractKotlinRepo(t, valueShapes)
	const run = "src/main/kotlin/app.Svc.run"
	calls := func(name, target string) bool {
		f, ok := findFact(ff, "src/main/kotlin/"+name)
		if !ok {
			t.Fatalf("no symbol %s", name)
		}
		return f.HasRelation(facts.RelCalls, target)
	}
	for _, name := range []string{
		"Use.chain", "Use.viaThis", "Use.inherited", "Use.fallback", "Use.memberLoop",
		"construct", "cast", "global", "globalCaps", "companion", "entryMember", "ifElse",
		"orReturn", "notNull", "loop", "useBlock", "letIt", "afterLoop",
	} {
		if !calls("api."+name, run) {
			t.Errorf("%s must call Svc.run", name)
		}
		if !calls("api."+name, "run") {
			t.Errorf("%s must keep the bare name beside the bound call", name)
		}
	}
	for _, name := range []string{
		"Use.ownMember", "mixed", "shadowParam", "shadowLocal", "shadowLambda", "shadowPair",
		"shadowLoop", "shadowNested", "loopOfUnknown", "unknown",
	} {
		if calls("api."+name, run) {
			t.Errorf("%s has no receiver known to be a Svc", name)
		}
	}
	if !calls("app.Holder.ownCompanion", run) {
		t.Error("a class names its companion's property alone")
	}
	if !calls("app.Holder.lazily", run) {
		t.Error("also returns what it is called on")
	}
	if !calls("app.Holder.nested", "src/main/kotlin/app.Holder.Part.size") {
		t.Error("an element of a list of a nested type is of that type")
	}
	if !calls("api.entry", "src/main/kotlin/app.Mode.go") {
		t.Error("an enum entry is of the enum's type")
	}
	if !calls("app.ownLog", "src/main/kotlin/app.Other.run") || calls("app.ownLog", run) {
		t.Error("a file's own private property comes before another file's of that name")
	}
	for _, f := range ff {
		if f.PropAny(propValueType) != nil {
			t.Errorf("%s keeps %s, which must not leave the extractor", f.Name, propValueType)
		}
	}
}
