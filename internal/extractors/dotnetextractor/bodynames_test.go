package dotnetextractor

import (
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// wantBody checks the calls and instantiates edges of a symbol or file reference: every
// edge of has is there, none of hasNot is.
func wantBody(t *testing.T, ff []facts.Fact, name string, has, hasNot []string) {
	t.Helper()
	got := map[string]bool{}
	found := false
	for _, f := range ff {
		if f.Name != name || f.Kind != facts.KindSymbol && f.Kind != facts.KindFileRef {
			continue
		}
		found = true
		for _, r := range f.Relations {
			got[r.Kind+" "+r.Target] = true
		}
	}
	if !found {
		t.Fatalf("no fact %q", name)
	}
	for _, e := range has {
		if !got[e] {
			t.Errorf("%s: missing %q; got %v", name, e, got)
		}
	}
	for _, e := range hasNot {
		if got[e] {
			t.Errorf("%s: unexpected %q", name, e)
		}
	}
}

// A static receiver and a created type are looked up where they are written. A type of a
// namespace the file does not open is not what its short name means: that is a library's.
func TestExtract_BodyNamesBindInScope(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"src/A/A.csproj":  `<Project Sdk="Microsoft.NET.Sdk"></Project>`,
		"src/A/Helper.cs": "namespace A;\npublic static class Helper { public static void Run() {} }\npublic class Helper2 {}\npublic class Box<T> { public static int Size; }\n",
		"src/B/B.csproj":  `<Project Sdk="Microsoft.NET.Sdk"></Project>`,
		"src/B/U.cs": `using Lib;
namespace B;
public class U
{
    public void G(IServiceCollection s) { Helper.Run(); new Helper2(); s.AddScoped<Helper2>(); }
}
`,
		"src/C/C.csproj": `<Project Sdk="Microsoft.NET.Sdk"><ItemGroup><ProjectReference Include="..\A\A.csproj" /></ItemGroup></Project>`,
		"src/C/U.cs": `using A;
using H2 = A.Helper2;
namespace C;
public class U
{
    public void G(IServiceCollection s) { Helper.Run(); new Helper2(); s.AddScoped<Helper2>(); var n = Box<int>.Size; }
    public void Alias() { new H2(); }
    public unsafe void Pointer() { p = &Helper.Run; }
    public void Cut(int x) { var b = new Box<(int A, int B)>(x); }
    public void Own<Helper>() { Helper.Run(); }
}
`,
		// The outer namespaces are in scope.
		"src/A/Inner/In.cs": "namespace A.Inner.Deep;\npublic class In { public void G() { Helper.Run(); new Helper2(); } }\n",
	})
	wantBody(t, ff, "src/B.U.G",
		[]string{"calls Helper.Run", "instantiates Helper2"},
		[]string{"calls src/A.Helper.Run", "calls src/A.Helper", "instantiates src/A.Helper2"})
	wantBody(t, ff, "src/C.U.G",
		[]string{"calls src/A.Helper.Run", "calls src/A.Helper", "instantiates src/A.Helper2", "calls src/A.Box.Size", "calls src/A.Box"}, nil)
	wantBody(t, ff, "src/C.U.Alias", []string{"instantiates src/A.Helper2"}, nil)
	wantBody(t, ff, "src/C.U.Pointer", []string{"calls src/A.Helper.Run"}, nil)
	wantBody(t, ff, "src/C.U.Cut", []string{"instantiates src/A.Box"}, nil)
	wantBody(t, ff, "src/C.U.Own", []string{"calls Helper.Run"}, []string{"calls src/A.Helper.Run", "calls src/A.Helper"})
	wantBody(t, ff, "src/A/Inner.In.G", []string{"calls src/A.Helper.Run", "instantiates src/A.Helper2"}, nil)
}

// A using inside a namespace is looked up from there.
func TestExtract_BodyNamesThroughARelativeUsing(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"src/App/App.csproj": `<Project Sdk="Microsoft.NET.Sdk"></Project>`,
		"src/App/Limits.cs":  "namespace Acme.Constants;\npublic static class Limits { public static class Daily { public const int Max = 1; } }\n",
		"src/App/U.cs":       "using Acme.Constants;\nnamespace Acme.App;\nusing static Limits;\npublic class U { public int G() { return Daily.Max; } }\n",
		"src/App/Other.cs":   "namespace Acme.Constants;\npublic static class Daily { public const int Max = 1; }\n",
		"src/App/V.cs":       "namespace Acme.App;\nusing Constants;\npublic class V { public int G(int x) { return Limits.Daily.Max; } }\n",
	})
	wantBody(t, ff, "src/App.U.G", []string{"calls src/App.Limits.Daily.Max", "calls src/App.Limits.Daily"}, nil)
	wantBody(t, ff, "src/App.V.G", []string{"calls src/App.Limits.Daily"}, nil)
}

// Global usings reach a project from its own files, from the files it links and from a
// shared project, whose files see those of the projects that import it. One may give an
// alias, or name an assembly by its extern alias.
func TestExtract_BodyNamesThroughGlobalUsings(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"src/Lib/Lib.csproj":          `<Project Sdk="Microsoft.NET.Sdk"></Project>`,
		"src/Lib/Types.cs":            "namespace Lib.Text;\npublic class Edit { public static void Run() {} }\n",
		"src/Lib/More.cs":             "namespace Lib.More;\npublic class Extra {}\n",
		"src/Lib/Third.cs":            "namespace Lib.Third;\npublic class Other {}\n",
		"src/App/App.csproj":          `<Project Sdk="Microsoft.NET.Sdk"><Import Project="..\Shared\Shared.projitems" /><ItemGroup><Using Include="Lib.Text.Edit" Alias="TextEdit" /><Compile Include="..\Usings.cs" /></ItemGroup></Project>`,
		"src/App/U.cs":                "namespace App;\npublic class U { public void G() { TextEdit.Run(); new Extra(); new Other(); } }\n",
		"src/Usings.cs":               "extern alias L;\nglobal using L::Lib.More;\n",
		"src/Shared/Shared.projitems": `<Project></Project>`,
		"src/Shared/Globals.cs":       "global using Lib.Third;\n",
		"src/Shared/S.cs":             "namespace Shared;\npublic class S { public void G() { TextEdit.Run(); new Extra(); } }\n",
	})
	wantBody(t, ff, "src/App.U.G", []string{"calls src/Lib.Edit.Run", "instantiates src/Lib.Extra", "instantiates src/Lib.Other"}, nil)
	wantBody(t, ff, "src/Shared.S.G", []string{"calls src/Lib.Edit.Run", "instantiates src/Lib.Extra"}, nil)
}

// Two projects with a type of one name each use their own.
func TestExtract_BodyNamesBindToTheirOwnProject(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"src/A/A.csproj":  `<Project Sdk="Microsoft.NET.Sdk"></Project>`,
		"src/A/Util.cs":   "namespace Shared;\ninternal static class Util { public static void Run() {} }\n",
		"src/A/User.cs":   "namespace Shared;\nclass UserA { void G() { Util.Run(); } }\n",
		"src/B/B.csproj":  `<Project Sdk="Microsoft.NET.Sdk"></Project>`,
		"src/B/Util.cs":   "namespace Shared;\ninternal static class Util { public static void Run() {} }\n",
		"src/B/User.cs":   "namespace Shared;\nclass UserB { void G() { Util.Run(); } }\n",
		"src/B/Nested.cs": "namespace Other;\nclass N { class Util { public static int X; } int G() { return Util.X; } }\n",
	})
	wantBody(t, ff, "src/A.UserA.G", []string{"calls src/A.Util.Run"}, []string{"calls src/B.Util.Run"})
	wantBody(t, ff, "src/B.UserB.G", []string{"calls src/B.Util.Run"}, []string{"calls src/A.Util.Run"})
	wantBody(t, ff, "src/B.N.G", []string{"calls src/B.N.Util.X"}, []string{"calls src/B.Util.X"})
}

// A reference the build files do not show is not a reason to lose an edge: a file that
// writes the namespace of an internal type is bound to it as before.
func TestExtract_BodyNamesOfAnUnreadReferenceStillBind(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"src/A/A.csproj": `<Project Sdk="Microsoft.NET.Sdk"></Project>`,
		"src/A/Util.cs":  "namespace A;\ninternal static class Util { public static void Run() {} }\ninternal class Made {}\n",
		"src/B/B.csproj": `<Project Sdk="Microsoft.NET.Sdk"><Import Project="$(Unknown)\refs.props" /></Project>`,
		"src/B/U.cs":     "using A;\nnamespace B;\npublic class U { public void G() { Util.Run(); new Made(); } }\n",
	})
	wantBody(t, ff, "src/B.U.G", []string{"calls src/A.Util.Run", "calls src/A.Util", "instantiates src/A.Made"}, nil)
}

// A member that is a type is the type, whichever file of a partial outer type has it.
func TestExtract_BodyNamesNestedTypeOfAPartialType(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"src/App/App.csproj":      `<Project Sdk="Microsoft.NET.Sdk"></Project>`,
		"src/App/Win/Interop.cs":  "internal static partial class Interop { internal static class Kernel { public const int X = 1; } }\n",
		"src/App/Unix/Interop.cs": "internal static partial class Interop { internal static class Sys { public const int X = 1; } }\n",
		"src/App/U.cs":            "namespace App;\npublic class U { public int G() { return Interop.Kernel.X + Interop.Sys.X; } }\n",
	})
	wantBody(t, ff, "src/App.U.G", []string{"calls src/App/Win.Interop.Kernel", "calls src/App/Unix.Interop.Sys"}, nil)
}

// A property or local that has a type's name hides it, unless it is of that type.
func TestExtract_BodyNamesHiddenByAValue(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"src/App/App.csproj": `<Project Sdk="Microsoft.NET.Sdk"></Project>`,
		"src/App/Types.cs": `namespace App;
public class Orders { public static int Count; }
public class Color { public static int Red; }
public interface IOrders { int Count { get; } }
public class Base { protected IOrders Orders { get; } }
`,
		"src/App/Own.cs":      "namespace App;\npublic class Own { IOrders Orders { get; } Color Color { get; } public int G() { return Orders.Count + Color.Red; } }\n",
		"src/App/Derived.cs":  "namespace App;\npublic class Derived : Base { public int G() { return Orders.Count; } }\n",
		"src/App/IHas.cs":     "namespace App;\npublic interface IHas { IOrders Orders { get; } }\n",
		"src/App/Explicit.cs": "namespace App;\npublic class Explicit : IHas { IOrders IHas.Orders => null; public int G() { return Orders.Count; } }\n",
		"src/Two/Two.csproj":  `<Project Sdk="Microsoft.NET.Sdk"><ItemGroup><ProjectReference Include="..\App\App.csproj" /></ItemGroup></Project>`,
		"src/Two/Plain.cs":    "namespace App;\npublic partial class Plain { IOrders Orders { get; } }\n",
		"src/App/Sig.cs":      "namespace App;\npublic class Sig : Base { public Sig(int n = Orders.Count) { } }\n",
		"src/App/Plain.cs":    "namespace App;\npublic class Plain { public int G() { return Orders.Count; } public int L(IOrders Orders) { return Orders.Count; } }\n",
	})
	hidden := []string{"calls src/App.Orders.Count", "calls src/App.Orders"}
	wantBody(t, ff, "src/App.Own.G", []string{"calls src/App.Color.Red", "calls src/App.IOrders.Count"}, hidden)
	wantBody(t, ff, "src/App.Derived.G", []string{"calls src/App.IOrders.Count"}, hidden)
	wantBody(t, ff, "src/App.Plain.G", hidden, nil)
	wantBody(t, ff, "src/App.Explicit.G", hidden, nil)
	wantBody(t, ff, "src/App.Sig.Sig", nil, append(hidden, "calls Orders.Count"))
	wantBody(t, ff, "src/App.Plain.L", nil, hidden)
}

// Top-level statements bind their static calls, and an enum member's value what it reads.
func TestExtract_BodyNamesOutsideAMember(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"src/App/App.csproj":       `<Project Sdk="Microsoft.NET.Sdk"><ItemGroup><Using Include="App.Core" /></ItemGroup></Project>`,
		"src/App/Core/Boot.cs":     "namespace App.Core;\npublic static class Boot { public static void Start() {} }\npublic class Host {}\n",
		"src/App/Core/Limits.cs":   "namespace App.Core;\npublic static class Limits { public const int Max = 3; }\npublic enum Size { Small = Limits.Max, Big = Unknown.Max }\n",
		"src/App/Program.cs":       "Boot.Start();\nnew Host();\nConsole.WriteLine();\n",
		"src/App/Endpoints.cs":     "namespace App.Core;\npublic static class Endpoints { public static void Map(WebApplication app) { app.MapGet(\"/x\", () => Boot.Start()); } }\n",
		"src/Other/Other.csproj":   `<Project Sdk="Microsoft.NET.Sdk"></Project>`,
		"src/Other/Other.cs":       "namespace Other;\npublic class Console { public static void WriteLine() {} }\n",
		"src/Other/Placeholder.cs": "namespace Other;\npublic class Placeholder {}\n",
	})
	wantBody(t, ff, "src/App/Program.cs",
		[]string{"calls src/App/Core.Boot.Start", "calls src/App/Core.Boot", "instantiates src/App/Core.Host", "calls Console.WriteLine"},
		[]string{"calls src/Other.Console.WriteLine"})
	wantBody(t, ff, "src/App/Core.Size",
		[]string{"calls src/App/Core.Limits.Max", "calls src/App/Core.Limits"}, []string{"calls Unknown.Max"})
	wantBody(t, ff, "src/App.Endpoints.handler:GET:2", []string{"calls src/App/Core.Boot.Start"}, nil)
	for _, f := range ff {
		if f.PropAny(propScope) != nil {
			t.Errorf("%s keeps the prop %q", f.Name, propScope)
		}
		for _, r := range f.Relations {
			if r.Target != "" && r.Target[0] < ' ' {
				t.Errorf("%s: marked target %q", f.Name, r.Target)
			}
		}
	}
}

// ImplicitUsings opens the SDK's namespaces, set by the project or by a file above it.
func TestExtract_BodyNamesThroughImplicitUsings(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"src/Core/Core.csproj":   `<Project Sdk="Microsoft.NET.Sdk"></Project>`,
		"src/Core/Path.cs":       "namespace System.IO;\npublic static class Path { public static string Join() => null; }\n",
		"Directory.Build.props":  `<Project><PropertyGroup><ImplicitUsings>enable</ImplicitUsings></PropertyGroup></Project>`,
		"src/App/App.csproj":     `<Project Sdk="Microsoft.NET.Sdk"></Project>`,
		"src/App/U.cs":           "namespace App;\npublic class U { public void G() { Path.Join(); } }\n",
		"src/Off/Off.csproj":     `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><ImplicitUsings>disable</ImplicitUsings></PropertyGroup></Project>`,
		"src/Off/U.cs":           "namespace Off;\npublic class U { public void G() { Path.Join(); } }\n",
		"src/Plain/Plain.csproj": `<Project><PropertyGroup></PropertyGroup></Project>`,
	})
	wantBody(t, ff, "src/App.U.G", []string{"calls src/Core.Path.Join"}, nil)
	wantBody(t, ff, "src/Off.U.G", []string{"calls Path.Join"}, []string{"calls src/Core.Path.Join"})
}

// What the build may open, and is not read, keeps the binding by simple name: a using in a
// branch of another configuration, and a file whose namespace did not parse.
func TestExtract_BodyNamesWhereTheUsingsAreNotKnown(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"src/A/A.csproj": `<Project Sdk="Microsoft.NET.Sdk"></Project>`,
		"src/A/T.cs":     "namespace A;\npublic static class Tool { public static void Run() {} }\n",
		"src/B/B.csproj": `<Project Sdk="Microsoft.NET.Sdk"></Project>`,
		"src/B/U.cs":     "#if NET\nusing System;\n#else\nusing A;\n#endif\nnamespace B;\npublic class U { public void G() { Tool.Run(); } }\n",
		"src/B/V.cs":     "using System;\nnamespace B;\npublic class V { public void G() { Tool.Run(); } }\n",
		"src/A/K.cs":     "\ufeff#if REMOTE\nnamespace A.Remote;\n#else\nnamespace A.Input;\n#endif\npublic enum Key { F1 }\n",
		"src/B/K.cs":     "using A.Input;\nnamespace B;\npublic class K { public Key G() { return Key.F1; } }\n",
		"src/B/W.cs":     "namespace B\n{\n}}}\npublic class W { public void G() { Tool.Run(); } }\n",
	})
	wantBody(t, ff, "src/B.U.G", []string{"calls src/A.Tool.Run"}, nil)
	wantBody(t, ff, "src/B.V.G", []string{"calls Tool.Run"}, []string{"calls src/A.Tool.Run"})
	wantBody(t, ff, "src/B.K.G", []string{"calls src/A.Key.F1"}, nil)
	if ns := symbolNamed(t, ff, "src/A.Key").PropString("namespace"); ns != "A.Remote" {
		t.Errorf("a conditional directive after a byte order mark was not read: namespace %q", ns)
	}
	wantBody(t, ff, "src/B.W.G", []string{"calls src/A.Tool.Run"}, nil)
}

// A namespace with a part under a conditional directive is one name.
func TestExtract_NamespaceWithAConditionalPart(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"src/A/A.csproj": `<Project Sdk="Microsoft.NET.Sdk"></Project>`,
		"src/A/T.cs":     "namespace A.Core;\npublic static class Tool { public static void Run() {} }\n",
		"src/A/U.cs":     "namespace A.Core\n#if EXT\n    .Ext\n#endif\n{\n    public class U { public void G() { Tool.Run(); } }\n}\n",
	})
	if ns := symbolNamed(t, ff, "src/A.U").PropString("namespace"); ns != "A.Core.Ext" {
		t.Errorf("namespace %q, want A.Core.Ext", ns)
	}
	wantBody(t, ff, "src/A.U.G", []string{"calls src/A.Tool.Run"}, nil)
}

// A type in no namespace is seen by the project that compiles its file.
func TestExtract_BodyNamesOfALinkedFileInNoNamespace(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"src/Common/Fail.cs": "public class Fail {}\n",
		"src/A/A.csproj":     `<Project Sdk="Microsoft.NET.Sdk"><ItemGroup><Compile Include="..\Common\Fail.cs" /></ItemGroup></Project>`,
		"src/A/U.cs":         "namespace A;\npublic class U { public void G() { new Fail(); } }\n",
		"src/B/B.csproj":     `<Project Sdk="Microsoft.NET.Sdk"></Project>`,
		"src/B/U.cs":         "namespace B;\npublic class U { public void G() { new Fail(); } }\n",
	})
	wantBody(t, ff, "src/A.U.G", []string{"instantiates src/Common.Fail"}, nil)
	wantBody(t, ff, "src/B.U.G", []string{"instantiates Fail"}, []string{"instantiates src/Common.Fail"})
}
