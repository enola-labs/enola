package swiftextractor

import (
	"slices"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// A classic project: groups with paths, a framework target whose sources are file
// references, an app target that depends on it and on a local package product.
const classicPBXProj = `// !$*UTF8*$!
{
	archiveVersion = 1;
	objects = {
		ROOT /* Project object */ = {isa = PBXProject; mainGroup = MAIN; projectDirPath = ""; targets = (TCORE, TAPP, TTEST); packageReferences = (PKG); };
		MAIN = {isa = PBXGroup; children = (GCORE, GAPP, GTEST); sourceTree = "<group>"; };
		GCORE = {isa = PBXGroup; children = (FSTORE, GMODEL); path = Core; sourceTree = "<group>"; };
		GMODEL = {isa = PBXGroup; children = (FITEM); path = Model; sourceTree = "<group>"; };
		GAPP = {isa = PBXGroup; children = (FMAIN, GVIEWS); path = App; sourceTree = "<group>"; };
		GVIEWS = {isa = PBXGroup; children = (FLABEL); path = Views; sourceTree = "<group>"; };
		GTEST = {isa = PBXGroup; children = (FTEST); name = "Tests"; sourceTree = "<group>"; };
		FSTORE = {isa = PBXFileReference; path = Store.swift; sourceTree = "<group>"; };
		FITEM = {isa = PBXFileReference; path = "Item.swift"; sourceTree = "<group>"; };
		FMAIN = {isa = PBXFileReference; path = AppMain.swift; sourceTree = "<group>"; };
		FLABEL = {isa = PBXFileReference; path = Label.swift; sourceTree = "<group>"; };
		FTEST = {isa = PBXFileReference; path = CoreTests/CoreTests.swift; sourceTree = SOURCE_ROOT; };
		BSTORE = {isa = PBXBuildFile; fileRef = FSTORE; };
		BITEM = {isa = PBXBuildFile; fileRef = FITEM; };
		BMAIN = {isa = PBXBuildFile; fileRef = FMAIN; };
		BLABEL = {isa = PBXBuildFile; fileRef = FLABEL; };
		SCORE = {isa = PBXSourcesBuildPhase; files = (BSTORE, BITEM, ); };
		SAPP = {isa = PBXSourcesBuildPhase; files = (BMAIN, BLABEL); };
		TCORE = {isa = PBXNativeTarget; name = Core; buildPhases = (SCORE); productType = "com.apple.product-type.framework"; };
		TAPP = {isa = PBXNativeTarget; name = App; buildPhases = (SAPP); dependencies = (DCORE); packageProductDependencies = (PPKIT); productType = "com.apple.product-type.application"; };
		TTEST = {isa = PBXNativeTarget; name = CoreTests; productType = "com.apple.product-type.bundle.unit-test"; };
		DCORE = {isa = PBXTargetDependency; targetProxy = PROXY; };
		PROXY = {isa = PBXContainerItemProxy; remoteGlobalIDString = TCORE; };
		PKG = {isa = XCLocalSwiftPackageReference; relativePath = Packages/Kit; };
		PPKIT = {isa = XCSwiftPackageProductDependency; package = PKG; productName = Kit; };
	};
	rootObject = ROOT;
}
`

func TestPBXProjTargetsAreRead(t *testing.T) {
	root, err := parsePlist([]byte(classicPBXProj))
	if err != nil {
		t.Fatal(err)
	}
	xp := &xcodeProject{targets: map[string]xcodeTarget{}, packages: map[string]xcodePackage{}}
	readPBXProject(xp, root, "ios")
	core := xp.targets["Core"]
	var srcs []string
	for _, s := range core.Sources {
		srcs = append(srcs, s.path)
	}
	if core.Type != "framework" || core.identity != "ios/Core" ||
		!slices.Equal(srcs, []string{"ios/Core/Store.swift", "ios/Core/Model/Item.swift"}) {
		t.Errorf("Core = %+v, sources %v", core, srcs)
	}
	app := xp.targets["App"]
	if app.Type != "application" || app.identity != "ios/App" {
		t.Errorf("App = %+v", app)
	}
	if !slices.Contains(app.Deps, xcodeDep{Target: "Core"}) || !slices.Contains(app.Deps, xcodeDep{Package: "Kit", Product: "Kit"}) {
		t.Errorf("App deps = %+v", app.Deps)
	}
	if xp.packages["Kit"].Path != "ios/Packages/Kit" {
		t.Errorf("packages = %+v", xp.packages)
	}
	if xp.targets["CoreTests"].Type != "bundle.unit-test" {
		t.Errorf("CoreTests = %+v", xp.targets["CoreTests"])
	}
}

// An Xcode 16 synchronized folder is a source folder of its target, less the
// membership exceptions the target declares for it.
func TestPBXProjSynchronizedFolder(t *testing.T) {
	root, err := parsePlist([]byte(`{
	objects = {
		ROOT = {isa = PBXProject; mainGroup = MAIN; targets = (TLIB); };
		MAIN = {isa = PBXGroup; children = (SYNC); sourceTree = "<group>"; };
		SYNC = {isa = PBXFileSystemSynchronizedRootGroup; exceptions = (EX); path = Lib; sourceTree = "<group>"; };
		EX = {isa = PBXFileSystemSynchronizedBuildFileExceptionSet; membershipExceptions = (Info.plist, Debug/Only.swift); target = TLIB; };
		TLIB = {isa = PBXNativeTarget; name = Lib; fileSystemSynchronizedGroups = (SYNC); productType = "com.apple.product-type.framework"; };
	};
	rootObject = ROOT;
}`))
	if err != nil {
		t.Fatal(err)
	}
	xp := &xcodeProject{targets: map[string]xcodeTarget{}, packages: map[string]xcodePackage{}}
	readPBXProject(xp, root, "")
	lib := xp.targets["Lib"]
	if len(lib.Sources) != 1 || lib.Sources[0].path != "Lib" || lib.identity != "Lib" ||
		!slices.Equal(lib.Sources[0].excludes, []string{"Info.plist", "Debug/Only.swift"}) {
		t.Errorf("Lib = %+v", lib)
	}
}

// Without project.yml, a repository's .xcodeproj (found directly or through a
// workspace) gives its targets: one framework module whose folders a call crosses
// within, and the app's call into it resolved.
func TestXcodeProjectTargetsBecomeModules(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"ios/Sample.xcodeproj/project.pbxproj":            classicPBXProj,
		"ios/Sample.xcworkspace/contents.xcworkspacedata": `<?xml version="1.0"?><Workspace version="1.0"><FileRef location="group:Sample.xcodeproj"></FileRef></Workspace>`,
		"ios/Core/Store.swift":                            "public func compute() -> Int { 1 }\n",
		"ios/Core/Model/Item.swift":                       "public struct Item { public func scaled() -> Int { compute() } }\n",
		"ios/App/AppMain.swift":                           "import Core\n\nfunc run() -> Int { compute() }\n",
		"ios/App/Views/Label.swift":                       "struct Label {}\n",
	})
	modules := map[string]facts.Fact{}
	for _, f := range ff {
		if f.Kind == facts.KindModule {
			modules[f.Name] = f
		}
	}
	if m := modules["ios/Core"]; m.PropString("xcode_target") != "Core" || m.PropString("module_role") != facts.ModuleRoleProduction {
		t.Errorf("ios/Core = %v", m.Props)
	}
	if _, ok := modules["ios/Core/Model"]; ok {
		t.Error("a folder of the Core target is a module of its own")
	}
	if got := freeCallTargets(ff, "ios/Core.Item.scaled"); !slices.Equal(got, []string{"ios/Core.compute"}) {
		t.Errorf("Item.scaled calls %v", got)
	}
	if got := freeCallTargets(ff, "ios/App.run"); !slices.Equal(got, []string{"ios/Core.compute"}) {
		t.Errorf("run calls %v", got)
	}
}

// A target is named by the module it builds when its build settings state it, and
// a target on a folder a Package.swift declares is the package's, not a second
// module of the same name.
func TestXcodeProjectModuleNamesAndPackageOverlap(t *testing.T) {
	pbx := `{
	objects = {
		ROOT = {isa = PBXProject; mainGroup = MAIN; targets = (TIOS, TMAC, TTOOL); };
		MAIN = {isa = PBXGroup; children = (GSRC, GTOOL); sourceTree = "<group>"; };
		GSRC = {isa = PBXGroup; children = (FA); path = Source; sourceTree = "<group>"; };
		GTOOL = {isa = PBXGroup; children = (FT); path = Tool; sourceTree = "<group>"; };
		FA = {isa = PBXFileReference; path = A.swift; sourceTree = "<group>"; };
		FT = {isa = PBXFileReference; path = T.swift; sourceTree = "<group>"; };
		BA = {isa = PBXBuildFile; fileRef = FA; };
		BA2 = {isa = PBXBuildFile; fileRef = FA; };
		BT = {isa = PBXBuildFile; fileRef = FT; };
		SIOS = {isa = PBXSourcesBuildPhase; files = (BA); };
		SMAC = {isa = PBXSourcesBuildPhase; files = (BA2); };
		STOOL = {isa = PBXSourcesBuildPhase; files = (BT); };
		LIOS = {isa = XCConfigurationList; buildConfigurations = (CIOS); };
		CIOS = {isa = XCBuildConfiguration; buildSettings = {PRODUCT_NAME = Kit; }; };
		LTOOL = {isa = XCConfigurationList; buildConfigurations = (CTOOL); };
		CTOOL = {isa = XCBuildConfiguration; buildSettings = {PRODUCT_NAME = "$(TARGET_NAME)"; }; };
		TIOS = {isa = PBXNativeTarget; name = "Kit iOS"; buildConfigurationList = LIOS; buildPhases = (SIOS); productType = "com.apple.product-type.framework"; };
		TMAC = {isa = PBXNativeTarget; name = "Kit macOS"; buildConfigurationList = LIOS; buildPhases = (SMAC); productType = "com.apple.product-type.framework"; };
		TTOOL = {isa = PBXNativeTarget; name = Tool; buildConfigurationList = LTOOL; buildPhases = (STOOL); productType = "com.apple.product-type.framework"; };
	};
	rootObject = ROOT;
}`
	root, err := parsePlist([]byte(pbx))
	if err != nil {
		t.Fatal(err)
	}
	xp := &xcodeProject{targets: map[string]xcodeTarget{}, packages: map[string]xcodePackage{}}
	readPBXProject(xp, root, "")
	if _, ok := xp.targets["Kit"]; !ok || len(xp.targets) != 2 {
		t.Errorf("targets = %v, want Kit (once) and Tool", xp.targets)
	}
	if _, ok := xp.targets["Tool"]; !ok {
		t.Error("a variable PRODUCT_NAME is not the target's name")
	}
	dropSPMTargets(xp, map[string]string{"Kit": "Source"})
	if _, ok := xp.targets["Kit"]; ok {
		t.Error("a target on a SwiftPM target's folder is kept")
	}
}

func TestXcodeProjectBesideAPackageIsOneModule(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"Package.swift":                        "// swift-tools-version:5.9\nimport PackageDescription\nlet package = Package(name: \"K\", targets: [.target(name: \"Core\", path: \"ios/Core\")])\n",
		"ios/Sample.xcodeproj/project.pbxproj": classicPBXProj,
		"ios/Core/Store.swift":                 "public func compute() -> Int { 1 }\n",
		"ios/Core/Model/Item.swift":            "public struct Item {}\n",
	})
	n := 0
	for _, f := range ff {
		if f.Kind == facts.KindModule && f.Name == "ios/Core" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("ios/Core emitted %d times", n)
	}
}
