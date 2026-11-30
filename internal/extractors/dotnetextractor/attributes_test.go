package dotnetextractor

import (
	"slices"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

const attributeTypes = `using System;
namespace Acme.Model;
public class OwnAttribute : Attribute { public OwnAttribute(Type t = null) { } }
public class GenAttribute<T> : Attribute { }
public class A1 {} public class A2 {} public class A3 {} public class A4 {} public class A5 {}
public class A6 {} public class A7 {} public class A8 {} public class A9 {}
public class B1 {} public class B2 {} public class B3 {} public class B4 {}
public static class Trim { public const int Members = 1; }
`

// An attribute's class, its type arguments and what its arguments name are uses by the
// declaration it is written on, wherever the grammar puts the attribute list.
func TestExtract_AttributesOfEveryTargetAreNamed(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"src/App/App.csproj":     `<Project Sdk="Microsoft.NET.Sdk"></Project>`,
		"src/App/Model/Types.cs": attributeTypes,
		"src/App/Assembly.cs": `using Acme.Model;
[assembly: Own(typeof(A1))]
[module: Gen<A2>]
`,
		"src/App/Plain.cs": `using System.Reflection;
[assembly: AssemblyTitle("plain")]
`,
		"src/App/Uses.cs": `using Acme.Model;
namespace Acme.App;
public abstract class Holder<[Own(typeof(A1))] T>([Own(typeof(A2))] int seed)
{
    [return: Own(typeof(A1))]
    public int Make<[Own(typeof(A3))] U>([Gen<A4>] int x, [Own(typeof(A5))] params int[] rest) => x;
    public int this[[Own(typeof(A6))] int key] => key;
}
public abstract class Trimmed<[Own(Trim.Members)] TOptions> { }
[Own(typeof(A1))]
public enum Level { [Own(typeof(A2))] Low }
[Own(typeof(A1))]
public delegate int Fetch<[Own(typeof(A2))] K>([Own(typeof(A3))] int key);
public record Person([property: Own(typeof(A7))] int Age);
`,
	})
	m := func(names ...string) []string {
		out := make([]string, len(names))
		for i, n := range names {
			out[i] = "src/App/Model." + n
		}
		return out
	}
	wantNames(t, ff, "src/App.Holder", m("OwnAttribute", "A1", "A2")...)
	wantNames(t, ff, "src/App.Holder.Make", m("OwnAttribute", "GenAttribute", "A1", "A3", "A4", "A5")...)
	wantNames(t, ff, "src/App.Holder.this[]", m("OwnAttribute", "A6")...)
	wantNames(t, ff, "src/App.Trimmed", m("OwnAttribute")...)
	if got := relTargets(symbolNamed(t, ff, "src/App.Trimmed"), facts.RelCalls); !slices.Contains(got, "src/App/Model.Trim") {
		t.Errorf("a type parameter's attribute argument is not read: calls %v", got)
	}
	wantNames(t, ff, "src/App.Level", m("OwnAttribute", "A1", "A2")...)
	wantNames(t, ff, "src/App.Fetch", m("OwnAttribute", "A1", "A2", "A3")...)
	wantNames(t, ff, "src/App.Person", m("OwnAttribute", "A7")...)

	for _, f := range ff {
		if f.Kind != facts.KindFileRef {
			continue
		}
		if f.Name != "src/App/Assembly.cs" {
			t.Errorf("file reference %s: an attribute from outside the repository left %v", f.Name, f.Relations)
			continue
		}
		got := relTargets(f, facts.RelNames)
		slices.Sort(got)
		if want := m("A1", "A2", "GenAttribute", "OwnAttribute"); !slices.Equal(got, want) {
			t.Errorf("assembly and module attributes name %v, want %v", got, want)
		}
	}
	if !slices.ContainsFunc(ff, func(f facts.Fact) bool { return f.Kind == facts.KindFileRef && f.Name == "src/App/Assembly.cs" }) {
		t.Error("an assembly attribute is no use of its class")
	}
}

// What a constructor passes to its base or to another constructor is called by the
// constructor, and by the type when a primary constructor passes it.
func TestExtract_ConstructorInitializersAreWalked(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"src/App/App.csproj": `<Project Sdk="Microsoft.NET.Sdk"></Project>`,
		"src/App/Help.cs": `namespace Acme;
public static class Help { public static int Make(object o) => 1; public const int Seed = 2; }
public class Arg { }
public class Kind { }
`,
		"src/App/Uses.cs": `namespace Acme;
public class Chained : Base
{
    public Chained(IClock clock) : base(Help.Make(new Arg()), typeof(Kind), clock.Now() ?? Local()) { }
    public Chained() : this(Help.Seed) { }
    private static int Local() => 1;
}
public class Primary(int x) : Base(Help.Make(x)) { }
public record Rec(int X) : Base(Help.Seed);
public interface IClock { int? Now(); }
`,
	})
	has := func(name, kind, target string) {
		t.Helper()
		for _, f := range ff {
			if f.Kind == facts.KindSymbol && f.Name == name && f.HasRelation(kind, target) {
				return
			}
		}
		t.Errorf("%s has no %s edge to %s", name, kind, target)
	}
	has("src/App.Chained.Chained", facts.RelCalls, "src/App.Help.Make")
	has("src/App.Chained.Chained", facts.RelInstantiates, "src/App.Arg")
	has("src/App.Chained.Chained", facts.RelNames, "src/App.Kind")
	has("src/App.Chained.Chained", facts.RelCalls, "src/App.Chained.Local")
	has("src/App.Chained.Chained", facts.RelCalls, "src/App.IClock.Now")
	has("src/App.Chained.Chained", facts.RelCalls, "src/App.Help.Seed")
	has("src/App.Primary", facts.RelCalls, "src/App.Help.Make")
	has("src/App.Rec", facts.RelCalls, "src/App.Help.Seed")
}

// A parameter's default value is read by the member that declares the parameter.
func TestExtract_ParameterDefaultsAreWalked(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"src/App/App.csproj": `<Project Sdk="Microsoft.NET.Sdk"></Project>`,
		"src/App/Help.cs": `namespace Acme;
public static class Help { public const int Limit = 2; }
public enum Mode { Fast }
public class Kind { }
`,
		"src/App/Uses.cs": `namespace Acme;
public class Holder(int seed = Help.Limit)
{
    public int Take(int n = Help.Limit, Mode mode = Mode.Fast) => n;
    public int this[int key = Help.Limit] => key;
    public string Named(string name = nameof(Kind), object o = default(Kind)) => name;
}
public delegate int Fetch(int n = Help.Limit);
public record Rec(int X = Help.Limit);
`,
	})
	for _, name := range []string{"src/App.Holder", "src/App.Holder.Take", "src/App.Holder.this[]", "src/App.Fetch", "src/App.Rec"} {
		if got := relTargets(symbolNamed(t, ff, name), facts.RelCalls); !slices.Contains(got, "src/App.Help.Limit") {
			t.Errorf("%s: parameter default not read, calls %v", name, got)
		}
	}
	if got := relTargets(symbolNamed(t, ff, "src/App.Holder.Take"), facts.RelCalls); !slices.Contains(got, "src/App.Mode.Fast") {
		t.Errorf("enum default not read, calls %v", got)
	}
	wantNames(t, ff, "src/App.Holder.Named", "src/App.Kind")
}

// A static member or a created type in a signature is the one the file sees: a library's
// type of the same simple name as a repository type, which a body would be bound to, is
// not that type.
func TestExtract_SignatureReferencesBindInScope(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"src/Lib/Lib.csproj": `<Project Sdk="Microsoft.NET.Sdk"></Project>`,
		"src/Lib/Comparer.cs": `namespace Acme.Lib;
public class ReferenceComparer { public static ReferenceComparer Instance; }
public enum Mode { Fast }
`,
		"src/App/App.csproj": `<Project Sdk="Microsoft.NET.Sdk"></Project>`,
		"src/App/Uses.cs": `using System.Collections.Generic;
namespace Acme.App;
public enum Mode { Slow }
public class Index : Base
{
    public Index(Mode mode = Mode.Slow) : base(ReferenceComparer.Instance, new ReferenceComparer()) { }
}
`,
	})
	ctor := symbolNamed(t, ff, "src/App.Index.Index")
	for _, r := range ctor.Relations {
		if r.Target == "src/Lib.ReferenceComparer" || r.Target == "src/Lib.ReferenceComparer.Instance" {
			t.Errorf("a library's ReferenceComparer bound to the repository's: %v", r)
		}
	}
	if !ctor.HasRelation(facts.RelCalls, "src/App.Mode.Slow") || !ctor.HasRelation(facts.RelCalls, "src/App.Mode") {
		t.Errorf("Mode.Slow is not bound to the namespace's own Mode: %v", ctor.Relations)
	}
}
