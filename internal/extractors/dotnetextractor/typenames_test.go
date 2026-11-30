package dotnetextractor

import (
	"slices"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// namedBy returns the targets of a symbol's names edges, sorted.
func namedBy(t *testing.T, ff []facts.Fact, name string) []string {
	t.Helper()
	return relTargets(symbolNamed(t, ff, name), facts.RelNames)
}

func wantNames(t *testing.T, ff []facts.Fact, name string, want ...string) {
	t.Helper()
	got := namedBy(t, ff, name)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("%s names %v, want %v", name, got, want)
	}
}

const typePositionTypes = `namespace Acme.Model;
public class A1 {} public class A2 {} public class A3 {} public class A4 {} public class A5 {}
public class A6 {} public class A7 {} public class A8 {} public class A9 {}
public class B1 {} public class B2 {} public class B3 {} public class B4 {} public class B5 {}
public class B6 {} public class B7 {} public class B8 {} public class B9 {}
public class Box<T> {}
`

// A type written as a declaration's type is a use of it. A field's, property's,
// event's or primary-constructor parameter's type is named by the type that holds it,
// private members included; a parameter's or return type, and a constraint of a
// method's type parameter, by the member.
func TestExtract_DeclarationTypesAreNamed(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"src/App/App.csproj":     `<Project Sdk="Microsoft.NET.Sdk"></Project>`,
		"src/App/Model/Types.cs": typePositionTypes,
		"src/App/Holder.cs": `using System.Collections.Generic;
using Acme.Model;
namespace Acme.App;
public class Holder<T> : List<B1> where T : B2
{
    public A1 Prop { get; set; }
    private A2 PrivateProp { get; set; }
    private readonly Dictionary<string, A3[]> _map;
    public A4? Field, Second;
    public event Handler<A5> Changed;
    public event Handler<A6> Explicit { add { } remove { } }
    public (A7 Left, A8 Right) Pair { get; }
    public A9 this[B3 key] => null;

    public Holder(B4 dep) { }
    public Box<B5> Make(B6 one, params B7[] rest) => null;
    public void Constrained<U>(U u, T t) where U : B8, new() { }
    public static Holder<T> operator +(Holder<T> a, B9 b) => a;
}
public delegate A1 Fetch<K>(A2 key, K other) where K : A3;
public record Person(A1 Home, List<A2> Others);
public class Service(A3 dep) { }
public interface IRepo { A1 Find(A2 key); }
`,
	})
	m := func(names ...string) []string {
		out := make([]string, len(names))
		for i, n := range names {
			out[i] = "src/App/Model." + n
		}
		return out
	}
	wantNames(t, ff, "src/App.Holder", m("A1", "A2", "A3", "A4", "A5", "A6", "A7", "A8", "A9", "B1", "B2")...)
	wantNames(t, ff, "src/App.Holder.this[]", m("B3")...)
	wantNames(t, ff, "src/App.Holder.Holder", m("B4")...)
	wantNames(t, ff, "src/App.Holder.Make", m("Box", "B5", "B6", "B7")...)
	wantNames(t, ff, "src/App.Holder.Constrained", m("B8")...)
	wantNames(t, ff, "src/App.Holder.operator+", append(m("B9"), "src/App.Holder")...)
	wantNames(t, ff, "src/App.Holder.Prop")
	wantNames(t, ff, "src/App.Fetch", m("A1", "A2", "A3")...)
	wantNames(t, ff, "src/App.Person", m("A1", "A2")...)
	wantNames(t, ff, "src/App.Service", m("A3")...)
	wantNames(t, ff, "src/App.IRepo.Find", m("A1", "A2")...)
}

// Types written in a body: locals, creation and other type arguments, casts, type
// tests, patterns, catch clauses, out variables, local functions and typed lambda
// parameters. The created type itself stays an instantiates edge.
func TestExtract_BodyTypesAreNamed(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"src/App/App.csproj":     `<Project Sdk="Microsoft.NET.Sdk"></Project>`,
		"src/App/Model/Types.cs": typePositionTypes,
		"src/App/Body.cs": `using Acme.Model;
namespace Acme.App;
public class Body
{
    public void Run(object o)
    {
        A1 local = null;
        var list = new List<A2>();
        var arr = new A3[3];
        var cast = (A4)o;
        var asT = o as A5;
        if (o is A6) { }
        if (o is A7 p) { }
        if (o is Box<A8> { } q) { }
        try { } catch (A9 ex) { }
        Get(out B1 outVar);
        B2 Local(B3 x) => null;
        Func<int> f = (B4 x) => 1;
        var d = EqualityComparer<B5>.Default;
        var t = typeof(Box<B6>);
        var k = o switch { B7 b => 1, B8 => 2, _ => 3 };
        using (B9 res = null) { }
    }
    public void Own<A1>(A1 x) { A1 y = x; void L<A2>(A2 z) { A2 w = z; } }
    public void Built() { var b = new A1(); }
}
`,
	})
	var want []string
	for _, n := range []string{"A1", "A2", "A3", "A4", "A5", "A6", "A7", "A8", "A9", "B1", "B2", "B3", "B4", "B5", "B6", "B7", "B8", "B9", "Box"} {
		want = append(want, "src/App/Model."+n)
	}
	wantNames(t, ff, "src/App.Body.Run", want...)
	wantNames(t, ff, "src/App.Body.Own")
	wantNames(t, ff, "src/App.Body.Built")
	if f := symbolNamed(t, ff, "src/App.Body.Built"); !hasRel(&f, facts.RelInstantiates, "src/App/Model.A1") {
		t.Errorf("new A1() must stay an instantiates edge; got %v", f.Relations)
	}
}

// A type name binds as C# looks it up: a type nested in an enclosing type or in a base
// class of one, then the namespaces outwards, then the file's usings and the
// project's global ones. A file that cannot see a type by the name it writes records
// nothing, whatever else in the repository has that short name.
func TestExtract_TypeNameScopes(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"src/App/App.csproj":     `<Project Sdk="Microsoft.NET.Sdk"><ItemGroup><Using Include="Acme.FromProject" /></ItemGroup></Project>`,
		"src/App/Usings.cs":      "global using Acme.Global;\n",
		"src/Other/Other.csproj": `<Project Sdk="Microsoft.NET.Sdk"></Project>`,
		"src/App/Lib/Types.cs": `namespace Acme.Lib { public class Seen { public class Inner {} } public class Only {} }
namespace Acme.Global { public class FromGlobal {} }
namespace Acme.FromProject { public class ViaProject {} }
namespace Acme.Hidden { public class Unseen {} public class Aliased { public class Deep {} } }
namespace Acme.App.Sub { public class Partial {} }
namespace Acme.Arity { public class Result {} }
`,
		"src/App/Use/Uses.cs": `using Acme.Lib;
using Short = Acme.Hidden.Aliased;
using Ar = Acme.Arity;
namespace Acme.App;
public class Parent { public class Kid {} public class Shadow {} }
public class Uses : Parent
{
    public class Seen {}
    public Seen Nested;
    public Kid Inherited;
    public FromGlobal G;
    public ViaProject V;
    public Short Al;
    public Short.Deep AlDeep;
    public Sub.Partial P;
    public global::Acme.Lib.Only Q;
    public Unseen No;
    public Uses Self;
}
public class Outer
{
    public Seen FromUsing;
    public Seen.Inner FromUsingNested;
    public Acme.Lib.Seen Full;
}
`,
		"src/Other/Elsewhere.cs": `namespace Acme.Elsewhere;
public class Elsewhere { public FromGlobal No; public ViaProject No2; public Only No3; }
`,
		"src/App/Arity.cs": `using Acme.Arity;
namespace Acme.App;
public class Arity { public Result<int> Generic; }
public class ArityPlain { public Result Plain; }
`,
	})
	wantNames(t, ff, "src/App/Use.Uses",
		"src/App/Use.Uses.Seen", "src/App/Use.Parent.Kid", "src/App/Lib.FromGlobal", "src/App/Lib.ViaProject",
		"src/App/Lib.Aliased", "src/App/Lib.Aliased.Deep", "src/App/Lib.Partial", "src/App/Lib.Only")
	wantNames(t, ff, "src/App/Use.Outer", "src/App/Lib.Seen", "src/App/Lib.Seen.Inner")
	wantNames(t, ff, "src/Other.Elsewhere")
	wantNames(t, ff, "src/App.Arity")
	wantNames(t, ff, "src/App.ArityPlain", "src/App/Lib.Result")
}

// One full name declared by two projects means the referencing project's own, else the
// one a project it references declares; between two it cannot see apart, neither.
func TestExtract_TypeNamePrefersOwnProject(t *testing.T) {
	const dup = "namespace Acme;\ninternal class Guard {}\n"
	ff := extractRepo(t, map[string]string{
		"src/A/A.csproj":   `<Project Sdk="Microsoft.NET.Sdk"></Project>`,
		"src/A/Guard.cs":   dup,
		"src/A/UseA.cs":    "namespace Acme;\npublic class UseA { private Guard _g; }\n",
		"src/B/B.csproj":   `<Project Sdk="Microsoft.NET.Sdk"></Project>`,
		"src/B/Guard.cs":   dup,
		"src/C/C.csproj":   `<Project Sdk="Microsoft.NET.Sdk"><ItemGroup><ProjectReference Include="..\A\A.csproj" /></ItemGroup></Project>`,
		"src/C/UseC.cs":    "namespace Acme;\npublic class UseC { private Guard _g; }\n",
		"src/D/D.csproj":   `<Project Sdk="Microsoft.NET.Sdk"></Project>`,
		"src/D/UseD.cs":    "namespace Acme;\npublic class UseD { private Guard _g; }\n",
		"src/B/Program.cs": "public class Program { }\npublic class UsesOwn { private Program _p; }\n",
		"src/D/Other.cs":   "namespace Acme.Other;\npublic class Other { private Program _p; }\n",
		"src/A/Near.cs":    "namespace Acme.Near;\npublic class Migrations {}\n",
		"src/B/Far.cs":     "namespace Acme.Far;\npublic class Migrations {}\n",
		"src/C/Two.cs":     "using Acme.Near;\nusing Acme.Far;\nnamespace Acme.Two;\npublic class Two { private Migrations _m; }\n",
	})
	wantNames(t, ff, "src/A.UseA", "src/A.Guard")
	wantNames(t, ff, "src/C.UseC", "src/A.Guard")
	wantNames(t, ff, "src/D.UseD")
	wantNames(t, ff, "src/B.UsesOwn", "src/B.Program")
	wantNames(t, ff, "src/D.Other")
	wantNames(t, ff, "src/C.Two", "src/A.Migrations")
}

// A copy of a runtime type that a project keeps to itself does not catch the name in
// other projects, nor through a reference that brings no assembly; nor does any type
// internal to a project the file's does not reference, and the search goes on past it.
func TestExtract_TypeNameSkipsInternalPolyfill(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"src/Pack/Pack.csproj":   `<Project><ItemGroup><ProjectReference Include="..\Tasks\Tasks.csproj" PrivateAssets="all" /></ItemGroup></Project>`,
		"src/Pack/Direct.cs":     "using System;\nnamespace Acme.Pack;\npublic class Direct { private ReadOnlySpan<int> _s; }\n",
		"src/App3/App3.csproj":   `<Project><ItemGroup><ProjectReference Include="..\Pack\Pack.csproj" /></ItemGroup></Project>`,
		"src/App3/Use.cs":        "using System;\nnamespace Acme.App3;\npublic class Use3 { private ReadOnlySpan<int> _s; }\n",
		"src/Tasks/Tasks.csproj": `<Project Sdk="Microsoft.NET.Sdk"></Project>`,
		"src/Tasks/Span.cs":      "namespace System;\nstruct ReadOnlySpan<T> {}\n",
		"src/Tasks/Own.cs":       "using System;\nnamespace Acme.Tasks;\npublic class Own { private ReadOnlySpan<int> _s; }\n",
		"src/App/App.csproj": `<Project Sdk="Microsoft.NET.Sdk"><ItemGroup>
<ProjectReference Include="..\Tasks\Tasks.csproj" ReferenceOutputAssembly="false" /></ItemGroup></Project>`,
		"src/Tasks/Buffer.cs": "namespace Acme;\ninternal class Buffer {}\n",
		"src/Lib/Lib.csproj":  `<Project Sdk="Microsoft.NET.Sdk"></Project>`,
		"src/Lib/Buffer.cs":   "namespace Acme.Pool;\npublic class Buffer {}\n",
		"src/App/Use.cs":      "using System;\nusing Acme.Pool;\nnamespace Acme.App;\npublic class Use { private ReadOnlySpan<int> _s; private Buffer _b; }\n",
		"src/App2/App2.csproj": `<Project Sdk="Microsoft.NET.Sdk"><ItemGroup>
<ProjectReference Include="..\Tasks\Tasks.csproj"><OutputItemType>Analyzer</OutputItemType></ProjectReference></ItemGroup></Project>`,
		"src/App2/Use.cs": "using System;\nnamespace Acme.App;\npublic class Use2 { private ReadOnlySpan<int> _s; }\n",
	})
	wantNames(t, ff, "src/App.Use", "src/Lib.Buffer")
	wantNames(t, ff, "src/App2.Use2")
	wantNames(t, ff, "src/Pack.Direct", "src/Tasks.ReadOnlySpan")
	wantNames(t, ff, "src/App3.Use3")
	wantNames(t, ff, "src/Tasks.Own", "src/Tasks.ReadOnlySpan")
}

// A shared project's sources are compiled by each project importing it, so its copy of
// a name is theirs, over an unrelated project's; and a path rooted in an MSBuild
// property is the project file that ends that way. A partial type spread over a
// project's directories is the half in the file named for it.
func TestExtract_TypeNameThroughSharedProject(t *testing.T) {
	const attr = "namespace System;\ninternal class NotNullAttribute : Attribute {}\n"
	const use = "using System;\nnamespace Acme;\npublic class Use%s { public void M([NotNull] object o) {} }\n"
	ff := extractRepo(t, map[string]string{
		"src/Shared/Shared.projitems":    `<Project></Project>`,
		"src/Shared/NotNull.cs":          attr,
		"src/App/App.csproj":             `<Project><Import Project="..\Shared\Shared.projitems" /></Project>`,
		"src/App/Use.cs":                 strings.ReplaceAll(use, "%s", "App"),
		"src/Var/Var.csproj":             `<Project><Import Project="$(Root)\Shared\Shared.projitems" /></Project>`,
		"src/Var/Use.cs":                 strings.ReplaceAll(use, "%s", "Var"),
		"src/None/None.csproj":           `<Project></Project>`,
		"src/None/Use.cs":                strings.ReplaceAll(use, "%s", "None"),
		"src/App/Adapt/WidgetAdapter.cs": "namespace Acme;\npublic partial class Widget {}\n",
		"src/App/Core/Widget.Alpha.cs":   "namespace Acme;\npublic partial class Widget {}\n",
		"src/App/Core/Widget.cs":         "namespace Acme;\npublic partial class Widget {}\n",
		"src/App/Zed/WidgetZed.cs":       "namespace Acme;\npublic partial class Widget {}\n",
		"src/App/Holder.cs":              "namespace Acme;\npublic class Holder { private Widget _w; }\n",
	})
	wantNames(t, ff, "src/App.UseApp.M", "src/Shared.NotNullAttribute")
	wantNames(t, ff, "src/Var.UseVar.M", "src/Shared.NotNullAttribute")
	wantNames(t, ff, "src/None.UseNone.M")
	wantNames(t, ff, "src/App.Holder", "src/App/Core.Widget")
}

// A Razor component that writes no @namespace is in its project's root namespace and
// the directories below it.
func TestExtract_TypeNameOfRazorComponent(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"src/Web/Web.csproj":       `<Project Sdk="Microsoft.NET.Sdk.Razor"><PropertyGroup><RootNamespace>Acme.Site</RootNamespace></PropertyGroup></Project>`,
		"src/Web/App.razor":        "<h1>x</h1>\n",
		"src/Web/Pages/Home.razor": "<h1>x</h1>\n",
		"src/Other/Other.csproj":   `<Project Sdk="Microsoft.NET.Sdk.Razor"></Project>`,
		"src/Other/App.razor":      "<h1>x</h1>\n",
		"src/Web/Program.cs":       "using Acme.Site;\nusing Acme.Site.Pages;\nroot.Add<App>(\"#app\");\nroot.Add<Home>(\"#home\");\n",
	})
	for i := range ff {
		if ff[i].Kind == facts.KindFileRef && ff[i].Name == "src/Web/Program.cs" {
			if got := relTargets(ff[i], facts.RelNames); !slices.Equal(got, []string{"src/Web.App", "src/Web/Pages.Home"}) {
				t.Errorf("names %v", got)
			}
			return
		}
	}
	t.Fatal("no file reference fact")
}

// Top-level statements that name only types from outside the repository leave no fact.
func TestExtract_TopLevelForeignTypesLeaveNoFact(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"src/App/App.csproj": `<Project Sdk="Microsoft.NET.Sdk"></Project>`,
		"src/App/Program.cs": "StringBuilder sb = null;\n",
	})
	for i := range ff {
		if ff[i].Kind == facts.KindFileRef {
			t.Errorf("unexpected %v", ff[i])
		}
	}
}

// A project compiles the files it names as well as those under it, and what it imports
// counts: a props file beside it, and the Directory.Build.props above it. A link under a
// Condition does not outrank the public declaration. A traversal or NoTargets project
// compiles nothing of what lies below it.
func TestExtract_TypeNameThroughLinksAndImports(t *testing.T) {
	const polyfill = "namespace System;\ninternal class HintAttribute : Attribute {}\n"
	use := func(name string) string {
		return "using System;\nnamespace Acme;\npublic class " + name + " { public void M([Hint] object o) {} }\n"
	}
	ff := extractRepo(t, map[string]string{
		"src/Base/Base.csproj":       `<Project Sdk="Microsoft.NET.Sdk"></Project>`,
		"src/Base/Hint.cs":           polyfill,
		"src/Linked/Linked.csproj":   `<Project><ItemGroup><Compile Include="..\Base\Hint.cs" /></ItemGroup></Project>`,
		"src/Linked/Use.cs":          use("Linked"),
		"src/Globbed/Globbed.csproj": `<Project><ItemGroup><Compile Include="..\Base\*.cs" LinkBase="x" /></ItemGroup></Project>`,
		"src/Globbed/Use.cs":         use("Globbed"),
		"src/Props/Props.csproj":     `<Project><Import Project="..\..\eng\Shared.props" /></Project>`,
		"src/Props/Use.cs":           use("Props"),
		"eng/Shared.props":           `<Project><ItemGroup><Compile Include="$(MSBuildThisFileDirectory)..\src\Base\Hint.cs" /></ItemGroup></Project>`,
		"mid/Directory.Build.props":  `<Project><ItemGroup><ProjectReference Include="$(MSBuildThisFileDirectory)..\src\Base\Base.csproj" /></ItemGroup></Project>`,
		"mid/Auto/Auto.csproj":       `<Project Sdk="Microsoft.NET.Sdk"></Project>`,
		"mid/Auto/Use.cs":            use("Auto"),
		"src/None/None.csproj":       `<Project Sdk="Microsoft.NET.Sdk"></Project>`,
		"src/None/Use.cs":            use("None"),

		"pub/Core/Core.csproj": `<Project Sdk="Microsoft.NET.Sdk"></Project>`,
		"pub/Core/Span.cs":     "namespace System;\npublic class Span2 {}\n",
		"pub/shim/Span.cs":     "namespace System;\ninternal class Span2 {}\n",
		"pub/App/App.csproj": `<Project><ItemGroup><ProjectReference Include="..\Core\Core.csproj" /></ItemGroup>
<ItemGroup Condition="'$(TargetFramework)' == 'net48'"><Compile Include="..\shim\Span.cs" /></ItemGroup></Project>`,
		"pub/App/Use.cs": "using System;\nnamespace Acme.Pub;\npublic class App { private Span2 _s; }\n",

		"pub/Stub/Stub.csproj": `<Project><ItemGroup><Compile Include="..\stubs\Kind.cs" /></ItemGroup></Project>`,
		"pub/stubs/Kind.cs":    "namespace System;\npublic class Kind {}\n",
		"pub/Impl/Impl.csproj": `<Project Sdk="Microsoft.NET.Sdk"></Project>`,
		"pub/Impl/Kind.cs":     "namespace System;\npublic class Kind {}\n",
		"pub/Free/Free.csproj": `<Project Sdk="Microsoft.NET.Sdk"></Project>`,
		"pub/Free/Use.cs":      "using System;\nnamespace Acme.Free;\npublic class Free { private Kind _k; }\n",

		"gather/all.csproj":       `<Project Sdk="Microsoft.Build.NoTargets/3.7.0"></Project>`,
		"gather/Common/Helper.cs": "namespace Acme.Gather;\ninternal class Helper {}\n",
		"gather/Lib/Lib.csproj":   `<Project Sdk="Microsoft.NET.Sdk"></Project>`,
		"gather/Lib/Lib.cs":       "namespace Acme.Gather;\npublic class Lib { private Helper _h; }\n",
	})
	for _, sym := range []string{"src/Linked.Linked.M", "src/Globbed.Globbed.M", "src/Props.Props.M", "mid/Auto.Auto.M"} {
		wantNames(t, ff, sym, "src/Base.HintAttribute")
	}
	wantNames(t, ff, "src/None.None.M")
	wantNames(t, ff, "pub/App.App", "pub/Core.Span2")
	wantNames(t, ff, "pub/Free.Free")
	wantNames(t, ff, "gather/Lib.Lib", "gather/Common.Helper")
}

// Each half of a partial type reads its types through its own file's usings, not
// through those of the file the merged symbol is recorded at.
func TestExtract_PartialHalvesKeepTheirUsings(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"src/App/App.csproj": `<Project Sdk="Microsoft.NET.Sdk"></Project>`,
		"src/App/Lib/T.cs":   "namespace Acme.Lib;\npublic class Wanted {}\n",
		"src/App/Lib2/T.cs":  "namespace Acme.Lib2;\npublic class Wanted {}\n",
		"src/App/W.A.cs":     "using Acme.Lib2;\nnamespace Acme;\npublic partial class W { private int _x; }\n",
		"src/App/W.B.cs":     "using Acme.Lib;\nnamespace Acme;\npublic partial class W { private Wanted _w; }\n",
	})
	wantNames(t, ff, "src/App.W", "src/App/Lib.Wanted")
}

// A program of top-level statements names types from its file: those the repository
// declares, and nothing else.
func TestExtract_TopLevelStatementTypes(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"src/App/App.csproj": `<Project Sdk="Microsoft.NET.Sdk"></Project>`,
		"src/App/Lib/T.cs":   "namespace Acme.Lib;\npublic class Opt {}\n",
		"src/App/Program.cs": "using Acme.Lib;\nList<Opt> opts = new();\nStringBuilder sb = null;\n",
	})
	for i := range ff {
		if ff[i].Kind == facts.KindFileRef {
			if got := relTargets(ff[i], facts.RelNames); !slices.Equal(got, []string{"src/App/Lib.Opt"}) {
				t.Errorf("file reference names %v", got)
			}
			return
		}
	}
	t.Fatal("no file reference fact")
}
