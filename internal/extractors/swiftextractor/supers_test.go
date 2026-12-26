package swiftextractor

import (
	"slices"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// super.m() runs the superclass's m, wherever its extension or its protocol's declares
// it, and nothing where the superclass is a framework's.
func TestSuperCall_RunsTheSuperclassMethod(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"Sources/App/Repo.swift": `import UIKit
protocol Greets { func wave() }
extension Greets { func hello() {} }
protocol Loud {}
extension Loud { func shout() {} }
protocol Extra {}
extension Extra { func own() {} }
class Repo: NSObject, Greets {
    func save(_ n: Int) -> Int { _ = URLSession.shared.dataTask(with: u); return n }
    func load() -> Int { 1 }
    func wave() {}
}
class Other { func save(_ n: Int) -> Int { n }; func only() {} }
`,
		"Sources/App/Ext/Repo+Ext.swift": `extension Repo { @objc func ext() {} }
extension Repo: Loud {}
extension UIView { func dim() {} }
`,
		"Sources/App/Audit.swift": `import UIKit
class AuditRepo: Repo, Extra {
    override func save(_ n: Int) -> Int { super.save(n) }
    func flush(_ xs: [Int]) { for x in xs { super.save(x) } }
    func viaSelf() -> Int { self.save(0) }
    override func ext() { super.ext() }
    func hello() { super.hello() }
    func own() { super.own() }
    func shout() { super.shout() }
}
extension AuditRepo { func more() { super.save(2) } }
class Leaf: AuditRepo { override func load() -> Int { super.load() } }
class Panel: UIView {
    override func layoutSubviews() { super.layoutSubviews() }
    func refresh() { super.layoutSubviews() }
    func only() { super.only() }
    func fade() { super.dim() }
}
`,
	})
	got := map[string]facts.Fact{}
	for _, f := range ff {
		if f.Kind == facts.KindSymbol {
			got[lastDotComponent(ownerOf(f.Name))+"."+lastDotComponent(f.Name)] = f
			if f.PropString(facts.PropSuperBase) != "" || f.PropStrings(facts.PropSuperCalls) != nil {
				t.Errorf("%s keeps the working props", f.Name)
			}
		}
	}
	for name, want := range map[string]struct {
		calls      []string
		unresolved []string
	}{
		"AuditRepo.save":       {[]string{"Repo.save"}, nil},
		"AuditRepo.flush":      {[]string{"Repo.save"}, nil},
		"AuditRepo.more":       {[]string{"Repo.save"}, nil},
		"AuditRepo.viaSelf":    {[]string{"AuditRepo.save"}, nil},
		"AuditRepo.ext":        {[]string{"Repo.ext"}, nil},
		"AuditRepo.hello":      {[]string{"Greets.hello"}, nil},
		"AuditRepo.shout":      {[]string{"Loud.shout"}, nil},
		"AuditRepo.own":        {nil, []string{"own"}},
		"Leaf.load":            {[]string{"Repo.load"}, nil},
		"Panel.layoutSubviews": {nil, []string{"layoutSubviews"}},
		"Panel.refresh":        {nil, []string{"layoutSubviews"}},
		"Panel.only":           {nil, []string{"only"}},
		"Panel.fade":           {[]string{"UIView.dim"}, nil},
	} {
		f, ok := got[name]
		if !ok {
			t.Errorf("no symbol %s", name)
			continue
		}
		var calls []string
		for _, r := range f.Relations {
			if r.Kind == facts.RelCalls {
				calls = append(calls, lastDotComponent(ownerOf(r.Target))+"."+lastDotComponent(r.Target))
			}
		}
		if !slices.Equal(calls, want.calls) || !slices.Equal(f.PropStrings(facts.PropUnresolvedSuper), want.unresolved) {
			t.Errorf("%s calls %v, unresolved %v; want %v, %v", name, calls, f.PropStrings(facts.PropUnresolvedSuper), want.calls, want.unresolved)
		}
	}
	if f := got["AuditRepo.flush"]; !slices.Equal(f.PropStrings("calls_in_loop"), []string{"Sources/App.Repo.save"}) {
		t.Errorf("calls_in_loop = %v", f.PropStrings("calls_in_loop"))
	}
	if f := got["AuditRepo.save"]; !f.PropBool("performs_io") {
		t.Errorf("save does its superclass's I/O: %v", f.Props)
	}
}
