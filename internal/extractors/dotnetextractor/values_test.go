package dotnetextractor

import (
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

func TestCSharpCallOnAValueOfPlainTypeIsAnEdge(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"App.csproj": `<Project Sdk="Microsoft.NET.Sdk"></Project>`,
		"App/Svc.cs": `namespace Acme.App;
public class Svc { public int Run() => 1; }
public class Other { public int Run() => 2; }
public class Base { public Svc Inherited = new Svc(); }
public class Holder : Base {
  public static readonly Svc Shared = new Svc();
  public Svc Inner { get; } = new Svc();
  public Svc[] All = {};
  public Holder Next() => this;
}
`,
		"App/Split.A.cs": `namespace Acme.App;
public partial class Split { public static Other First = new Other(); }
`,
		"App/Split.B.cs": `namespace Acme.App;
public partial class Split { public static Svc Second = new Svc(); }
`,
		"Api/Use.cs": `using System.Collections.Generic;
using Acme.App;
namespace Acme.Api;
public class Use {
  private readonly Holder h = new Holder();
  private readonly IReadOnlyList<Svc> all;
  public int Construct() => new Svc().Run();
  public int Cast(object o) => ((Svc)o).Run();
  public int As(object o) => (o as Svc).Run();
  public int Constant() => Holder.Shared.Run();
  public int OtherHalf() => Split.Second.Run();
  public int Chain() => h.Inner.Run();
  public int ViaThis() => this.h.Inner.Run();
  public int Inherited() => h.Inherited.Run();
  public int Deep() => h.Next().Inner.Run();
  private Holder Own() => h;
  public int OwnChain() => Own().Next().Inner.Run();
  public int DeepCall() => h.Next().Next().Inner.Run();
  public int NotNull(Holder? x) => x!.Inner.Run();
  public int Ternary(bool x) { var a = x ? new Svc() : new Svc(); return a.Run(); }
  public int OrThrow(Svc s) { var a = s ?? throw new System.Exception(); return a.Run(); }
  public int OrNew(Svc s) { var a = s ?? new Svc(); return a.Run(); }
  public int ViaVar() { var a = h.Inner; return a.Run(); }
  public void Loop(List<Svc> xs) { foreach (var a in xs) { a.Run(); } }
  public void LoopArray(Svc[] xs) { foreach (var a in xs) { a.Run(); } }
  public void LoopMember() { foreach (var a in all) { a.Run(); } }

  public int Mixed(bool x) { var a = x ? (object)new Svc() : new Other(); return a.Run(); }
  public int Array() => h.All.Run();
  public int Missing() => h.Nothing.Run();
  public int Unknown() => Library.Shared.Run();
  public void LoopUnknown(Dictionary<string, Svc> xs) { foreach (var a in xs) { a.Run(); } }
}
`,
	})
	const run = "App.Svc.Run"
	calls := func(name, target string) bool {
		for _, f := range ff {
			if f.Kind == facts.KindSymbol && strings.HasSuffix(f.Name, "."+name) {
				return f.HasRelation(facts.RelCalls, target)
			}
		}
		t.Fatalf("no symbol %s", name)
		return false
	}
	for _, name := range []string{
		"Construct", "Cast", "As", "Constant", "OtherHalf", "Chain", "ViaThis", "Use.Inherited", "Deep", "DeepCall", "OwnChain",
		"NotNull", "Ternary", "OrThrow", "OrNew", "ViaVar", "Loop", "LoopArray", "LoopMember",
	} {
		if !calls(name, run) {
			t.Errorf("%s must call Svc.Run", name)
		}
		if !calls(name, "Run") {
			t.Errorf("%s must keep the bare name beside the bound call", name)
		}
	}
	for _, name := range []string{"Mixed", "Array", "Missing", "Unknown", "LoopUnknown"} {
		if calls(name, run) {
			t.Errorf("%s has no receiver known to be a Svc", name)
		}
	}
}

func TestCSharpTypeParameterNamesNoClass(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"App.csproj": `<Project Sdk="Microsoft.NET.Sdk"></Project>`,
		"App/T.cs": `namespace Acme;
public class T { public static T Max; public bool Same(T o) => true; }
`,
		"App/Series.cs": `namespace Acme;
public class Series<T> {
  public bool Member() { var m = T.Max; return m.Same(m); }
  public bool Cast(object o) => ((T)o).Same(default);
}
`,
	})
	for _, f := range ff {
		if strings.Contains(f.Name, "Series.") && f.HasRelation(facts.RelCalls, "App.T.Same") {
			t.Errorf("%s: T is the type parameter, not the class", f.Name)
		}
	}
}
