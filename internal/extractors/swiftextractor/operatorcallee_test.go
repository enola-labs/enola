package swiftextractor

import (
	"slices"
	"testing"
)

// The grammar parses `a + f(x)` as a call whose callee is `a + f`, and `!f(x)` as a
// call whose callee is `!f`. The call is the right operand's, or the prefix
// operator's target's.
func TestSwiftCallUnderAnOperatorIsACall(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"Sources/App/Calc.swift": `
func g1(_ a: Int) -> Int { a }
func g2(_ a: Int) -> Int { a }
func g3(_ a: Int) -> Bool { true }
func g5(_ a: Int) -> Int { a }
func suffix(_ a: Int) -> String { "" }

final class Calc {
    func ok() -> Bool { true }
    func neg() -> Int { 1 }
    func p1(_ a: Int) -> Int { a + g1(a) }
    func p2(_ a: Int) -> Int { a * g2(a) }
    func p3(_ a: Int) -> Bool { !g3(a) }
    func p4(_ a: Int) -> Bool { !self.ok() }
    func p5(_ a: Int) -> String { "k" + "." + suffix(a) }
    func p6(_ a: Int) -> Int { -self.neg() - g5(a) }
}
`,
	})
	for fn, want := range map[string]string{
		"Sources/App.Calc.p1": "Sources/App.g1",
		"Sources/App.Calc.p2": "Sources/App.g2",
		"Sources/App.Calc.p3": "Sources/App.g3",
		"Sources/App.Calc.p4": "Sources/App.Calc.ok",
		"Sources/App.Calc.p5": "Sources/App.suffix",
		"Sources/App.Calc.p6": "Sources/App.g5",
	} {
		if calls := swCalls(t, ff, fn); !slices.Contains(calls, want) {
			t.Errorf("%s calls %v, want %s", fn, calls, want)
		}
	}
	if calls := swCalls(t, ff, "Sources/App.Calc.p6"); !slices.Contains(calls, "Sources/App.Calc.neg") {
		t.Errorf("p6 calls %v, want the negated self call too", calls)
	}
}

// `.member(...)` calls a static member of the type the context infers, or makes an
// enum case. Where the source states that type (a declared result, an annotation,
// self, a property's or a parameter's type), the call binds to that type's static
// method whose parameters take the labels the call writes. Nowhere else: not by
// name alone, not to an instance method, not to a method the labels do not fit,
// and not to the static factory the call is written in, which wraps a backing
// enum's case of the same name.
func TestSwiftImplicitMemberCallIsAUse(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"Sources/App/Types.swift": `
struct TLSConfiguration {
    static func inMemory(chain: [String], key: String? = nil) -> TLSConfiguration { TLSConfiguration() }
    static func pemFile(path: String) -> TLSConfiguration { TLSConfiguration() }
}
struct Address {
    enum Base { case ipv4(host: String), unix(path: String) }
    let base: Base
    static func ipv4(host: String) -> Address { Address(base: .ipv4(host: host)) }
    static func unix(path: String) -> Self { Self(base: .unix(path: path)) }
    static var local: Address { .unix(path: "/tmp/s") }
    static func loopback() -> Self { return .ipv4(host: "127.0.0.1") }
}
struct Auth {
    static func basic(realm: String) -> Auth { Auth() }
    static func bearer(realm: String) -> Auth { Auth() }
}
struct ServerConfig {
    var tls: TLSConfiguration?
    var address: Address
}
final class App {
    func start(value: Int) {}
}
func capture() -> Int { 1 }
`,
		"Sources/App/Server.swift": `
final class Server {
    var config: ServerConfig
    var tls: TLSConfiguration?
    func respond(to r: String, advertising auth: Auth) {}
    func configure(app: Server) {
        app.config.tls = .inMemory(chain: [])
        tls = .pemFile(path: "/k")
        let fallback: Address = .ipv4(host: "0.0.0.0")
        respond(to: "x", advertising: .basic(realm: "r"))
        let n = .capture()
        let r: Range = .start(value: 1)
        other.insert(.bearer(realm: "r"))
        let c: TLSConfiguration = .inMemory(certificates: [])
    }
}
`,
	})
	calls := swCalls(t, ff, "Sources/App.Server.configure")
	for _, want := range []string{
		"Sources/App.TLSConfiguration.inMemory", // a property's type, through another receiver
		"Sources/App.TLSConfiguration.pemFile",  // the enclosing type's property
		"Sources/App.Address.ipv4",              // an annotation
		"Sources/App.Auth.basic",                // a parameter's type
	} {
		if !slices.Contains(calls, want) {
			t.Errorf("configure calls %v, want %s", calls, want)
		}
	}
	for _, bad := range []string{"Sources/App.capture", "capture", "Sources/App.App.start", "start", "Sources/App.Auth.bearer", "bearer"} {
		if slices.Contains(calls, bad) {
			t.Errorf("configure calls %v: %s is not what its implicit member call names", calls, bad)
		}
	}
	// A property's getter calls in the name of the type that declares it.
	if calls := swCalls(t, ff, "Sources/App.Address"); !slices.Contains(calls, "Sources/App.Address.unix") {
		t.Errorf("Address calls %v, want Address.unix through local's declared type", calls)
	}
	if calls := swCalls(t, ff, "Sources/App.Address.loopback"); !slices.Contains(calls, "Sources/App.Address.ipv4") {
		t.Errorf("loopback calls %v, want Address.ipv4 through Self", calls)
	}
	for _, fn := range []string{"Sources/App.Address.ipv4", "Sources/App.Address.unix"} {
		if calls := swCalls(t, ff, fn); slices.Contains(calls, fn) {
			t.Errorf("%s calls %v: its implicit member is the backing enum's case", fn, calls)
		}
	}
	for _, f := range ff {
		for _, p := range []string{propImplicitCalls, propStaticLabels, propStatedType, propParamTypes} {
			if _, kept := f.Prop(p); kept {
				t.Errorf("%s: the walker's %s leaked into the facts", f.Name, p)
			}
		}
	}
}

// The type an implicit member call's context infers is stated through a tuple
// assignment's matching target, and through the right operand of `??`, whose type is
// that of the whole expression.
func TestSwiftImplicitMemberCallInTupleAndNilCoalescing(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"Sources/App/Source.swift": `
struct Source {
    static func capture(file: String = #file) -> Source { Source() }
    static func other() -> Source { Source() }
}
struct Status {
    static func ok() -> Status { Status() }
}
`,
		"Sources/App/Handler.swift": `
final class Handler {
    func handle(given: Source?) {
        let status: Status
        let source: Source
        (status, source) = (.ok(), given ?? .capture())
    }
    func plain() {
        let source: Source
        (_, source) = (1, .capture())
    }
}
`,
	})
	calls := swCalls(t, ff, "Sources/App.Handler.handle")
	for _, want := range []string{"Sources/App.Source.capture", "Sources/App.Status.ok"} {
		if !slices.Contains(calls, want) {
			t.Errorf("handle calls %v, want %s", calls, want)
		}
	}
	if slices.Contains(calls, "Sources/App.Source.other") {
		t.Errorf("handle calls %v: nothing calls other", calls)
	}
	if calls := swCalls(t, ff, "Sources/App.Handler.plain"); !slices.Contains(calls, "Sources/App.Source.capture") {
		t.Errorf("plain calls %v, want Sources/App.Source.capture", calls)
	}
}

// An unlabeled argument's implicit member takes the type of the parameter in the same
// place among the unlabeled ones: a factory and an `.init`. Two functions of the
// called name that state different types there leave it unbound.
func TestSwiftImplicitMemberInUnlabeledArgument(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"Sources/App/Drive.swift": `
struct Drive {
    let n: Int
    init(raw: Int) { n = raw }
    static func pulsing(_ n: Int) -> Drive { Drive(raw: -n) }
}
struct Tone {
    static func pulsing(_ n: Int) -> Tone { Tone() }
    static func soft() -> Tone { Tone() }
}
func paint(_ drive: Drive) -> Int { drive.n }
func mix(_ drive: Drive, with: Int, _ tone: Tone) -> Int { 0 }
func play(_ tone: Tone) {}
func play(_ drive: Drive) {}
func argument() -> Int { paint(.pulsing(4)) }
func argumentInit() -> Int { paint(.init(raw: 5)) }
func second() -> Int { mix(.pulsing(1), with: 2, .soft()) }
func ambiguous() { play(.pulsing(3)) }
`,
	})
	if calls := swCalls(t, ff, "Sources/App.argument"); !slices.Contains(calls, "Sources/App.Drive.pulsing") {
		t.Errorf("argument calls %v, want Drive.pulsing", calls)
	}
	if calls := swCalls(t, ff, "Sources/App.argumentInit"); !slices.Contains(calls, "Sources/App.Drive.init(raw:)") {
		t.Errorf("argumentInit calls %v, want Drive.init(raw:)", calls)
	}
	calls := swCalls(t, ff, "Sources/App.second")
	for _, want := range []string{"Sources/App.Drive.pulsing", "Sources/App.Tone.soft"} {
		if !slices.Contains(calls, want) {
			t.Errorf("second calls %v, want %s", calls, want)
		}
	}
	for _, bad := range []string{"Sources/App.Drive.pulsing", "Sources/App.Tone.pulsing"} {
		if calls := swCalls(t, ff, "Sources/App.ambiguous"); slices.Contains(calls, bad) {
			t.Errorf("ambiguous calls %v: two overloads state different types", calls)
		}
	}
}

// An implicit member passed to an initializer binds through the init's parameter,
// declared or memberwise, as it does through a function's (bughunt 424).
func TestSwiftImplicitMemberInInitializerArgument(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"Sources/App/Pane.swift": `
struct Pane {
    let n: Int
    static func toInit(_ n: Int) -> Pane { Pane(n: n) }
    static func toMemberwise(_ n: Int) -> Pane { Pane(n: n) }
    static func toUnlabeled(_ n: Int) -> Pane { Pane(n: n) }
    static func toOverload(_ n: Int) -> Pane { Pane(n: n) }
}
struct Tone {
    static func toOverload(_ n: Int) -> Tone { Tone() }
}
struct Window {
    let pane: Pane
    init(pane: Pane, title: String) { self.pane = pane }
    init(_ pane: Pane) { self.pane = pane }
}
struct Frame {
    init(content: Pane) {}
    init(content: Tone, extra: Int) {}
}
struct Sheet {
    let pane: Pane
    var title: String = ""
}
func initializer() -> Int { Window(pane: .toInit(3), title: "w").pane.n }
func unlabeled() -> Int { Window(.toUnlabeled(1)).pane.n }
func memberwise() -> Int { Sheet(pane: .toMemberwise(4)).pane.n }
func byLabels() { _ = Frame(content: .toOverload(1)) }
`,
	})
	for fn, want := range map[string]string{
		"Sources/App.initializer": "Sources/App.Pane.toInit",
		"Sources/App.unlabeled":   "Sources/App.Pane.toUnlabeled",
		"Sources/App.memberwise":  "Sources/App.Pane.toMemberwise",
		"Sources/App.byLabels":    "Sources/App.Pane.toOverload",
	} {
		if calls := swCalls(t, ff, fn); !slices.Contains(calls, want) {
			t.Errorf("%s calls %v, want %s", fn, calls, want)
		}
	}
	if calls := swCalls(t, ff, "Sources/App.byLabels"); slices.Contains(calls, "Sources/App.Tone.toOverload") {
		t.Errorf("byLabels calls %v: init(content:) takes a Pane", calls)
	}
}

// An implicit member written as an enum case's payload binds through the case's
// associated value, labelled or not, the case written implicitly or with its type
// (bughunt 425).
func TestSwiftImplicitMemberInEnumCasePayload(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"Sources/App/Site.swift": `
enum Site {
    case read(name: String, position: Int)
    static func labelled(worker: String) -> Site { .read(name: worker, position: -1) }
    static func unlabelled(worker: String) -> Site { .read(name: worker, position: -2) }
    static func qualified(worker: String) -> Site { .read(name: worker, position: -3) }
    static func second(worker: String) -> Site { .read(name: worker, position: -5) }
    static func read(worker: String) -> Site { .read(name: worker, position: -4) }
}
enum Tone {
    static func labelled(worker: String) -> Tone { Tone.x }
    case x
}
enum Violation {
    case orphan(id: Int, referencedBy: Site)
    case lone(Site), pair(Int, Site)
}
func labelled() -> Violation { .orphan(id: 1, referencedBy: .labelled(worker: "l")) }
func unlabelled() -> Violation { .lone(.unlabelled(worker: "u")) }
func qualified() -> Violation { Violation.orphan(id: 2, referencedBy: .qualified(worker: "q")) }
func second() -> Violation { .pair(1, .second(worker: "s")) }
func sameBaseName() -> Violation { .orphan(id: 3, referencedBy: .read(worker: "s")) }
`,
	})
	for fn, want := range map[string]string{
		"Sources/App.labelled":     "Sources/App.Site.labelled",
		"Sources/App.unlabelled":   "Sources/App.Site.unlabelled",
		"Sources/App.qualified":    "Sources/App.Site.qualified",
		"Sources/App.second":       "Sources/App.Site.second",
		"Sources/App.sameBaseName": "Sources/App.Site.read",
	} {
		if calls := swCalls(t, ff, fn); !slices.Contains(calls, want) {
			t.Errorf("%s calls %v, want %s", fn, calls, want)
		}
	}
	if calls := swCalls(t, ff, "Sources/App.labelled"); slices.Contains(calls, "Sources/App.Tone.labelled") {
		t.Errorf("labelled calls %v: the payload is a Site", calls)
	}
	for _, f := range ff {
		if _, ok := f.Props[propCaseParamTypes]; ok {
			t.Errorf("%s keeps %s: it must not leave the extractor", f.Name, propCaseParamTypes)
		}
	}
}

// An implicit member typed by an array's element type binds: in a literal the
// annotation types, and passed to append, insert or += on a value whose stated type
// is an array (bughunt 426).
func TestSwiftImplicitMemberTypedByArrayElement(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"Sources/App/Element.swift": `
struct Element {
    let n: Int
    static func inLiteral(_ n: Int) -> Element { Element(n: n) }
    static func appended(_ n: Int) -> Element { Element(n: n) }
    static func inserted(_ n: Int) -> Element { Element(n: n) }
    static func concatenated(_ n: Int) -> Element { Element(n: n) }
    static func reassigned(_ n: Int) -> Element { Element(n: n) }
    static func generic(_ n: Int) -> Element { Element(n: n) }
    static func member(_ n: Int) -> Element { Element(n: n) }
    static func param(_ n: Int) -> Element { Element(n: n) }
    static func shadowed(_ n: Int) -> Element { Element(n: n) }
}
struct Other {
    static func shadowed(_ n: Int) -> Other { Other() }
}
struct Holder {
    var items: [Element] = []
    mutating func add() { items.append(.member(1)); self.items += [.member(2)] }
}
func collect() -> [Int] {
    var out: [Element] = [.inLiteral(2)]
    out.append(.appended(3))
    out.insert(.inserted(4), at: 0)
    out += [.concatenated(5)]
    out = [.reassigned(6)]
    let more: Array<Element> = [.generic(7)]
    return (out + more).map(\.n)
}
func fill(_ into: inout [Element]) { into.append(.param(1)) }
func shadow(other: [Other]) {
    var out: [Element] = []
    out.removeAll()
    if true {
        var out = other
        out.append(.shadowed(1))
    }
}
`,
	})
	for fn, wants := range map[string][]string{
		"Sources/App.collect": {"Sources/App.Element.inLiteral", "Sources/App.Element.appended", "Sources/App.Element.inserted",
			"Sources/App.Element.concatenated", "Sources/App.Element.reassigned", "Sources/App.Element.generic"},
		"Sources/App.Holder.add": {"Sources/App.Element.member"},
		"Sources/App.fill":       {"Sources/App.Element.param"},
	} {
		calls := swCalls(t, ff, fn)
		for _, want := range wants {
			if !slices.Contains(calls, want) {
				t.Errorf("%s calls %v, want %s", fn, calls, want)
			}
		}
	}
	if calls := swCalls(t, ff, "Sources/App.shadow"); slices.Contains(calls, "Sources/App.Element.shadowed") {
		t.Errorf("shadow calls %v: the inner out is not stated an [Element]", calls)
	}
}
