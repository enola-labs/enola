package facts

import (
	"slices"
	"strings"
)

// sideAnywhere are directory names that mean "not the program" wherever they
// sit in a path. sideAtRoot mean it only as the first segment: `tools/` at the
// top of a repository is build tooling, and `app/modules/tools/` is a feature.
var (
	sideAnywhere = map[string]bool{
		"example": true, "examples": true, "sample": true, "samples": true,
		"demo": true, "demos": true, "benchmark": true, "benchmarks": true,
		"bench": true, "benches": true, "fixtures": true, "testdata": true,
		"script": true, "scripts": true, "tool": true,
		"migrate": true, "migrations": true,
		// Xcode's directory of preview assets, spelled as Xcode spells it.
		"Preview Content": true,
	}
	sideAtRoot = map[string]bool{
		"tools": true, "doc": true, "docs": true, "dev": true, "contrib": true,
		"hack": true, "eng": true, "build": true, "ci": true, "packaging": true,
	}
)

// jvmSourceDirs are the language directories of a Gradle or Maven source set.
var jvmSourceDirs = map[string]bool{"java": true, "kotlin": true, "scala": true, "groovy": true}

// jvmOrgSegments is how many leading package segments name the organisation.
const jvmOrgSegments = 3

// IsSidePath reports whether a repo-relative file lies in a directory that holds
// something other than the program: examples, scripts, migrations, or the tooling that
// builds and documents it. Test code is IsTestPath's question.
func IsSidePath(file string) bool {
	segments := strings.Split(file, "/")
	if len(segments) < 2 {
		return false
	}
	// A dot directory at the top holds configuration and automation.
	if strings.HasPrefix(segments[0], ".") || sideAtRoot[segments[0]] {
		return true
	}
	dirs := segments[:len(segments)-1]
	// Below a JVM source root (src/main/kotlin) the directories are a package name,
	// whose first segments name the organisation: com.google.samples and
	// com.example are the app, not a samples folder. What follows still says what
	// the code is: org.apache.spark.examples is examples.
	for i := 0; i+2 < len(dirs); i++ {
		if dirs[i] == "src" && jvmSourceDirs[dirs[i+2]] {
			root := i + 3
			dirs = append(slices.Clone(dirs[:root]), dirs[min(root+jvmOrgSegments, len(dirs)):]...)
			break
		}
	}
	for _, seg := range dirs {
		if sideAnywhere[seg] {
			return true
		}
		// Xcode keeps an app's SwiftUI preview apps under Previews/. In another
		// language, and in lowercase, the name is as often a product feature.
		if seg == "Previews" && strings.HasSuffix(file, ".swift") {
			return true
		}
		// A compound name such as `dubbo-demo` or `my_examples` says the same.
		for _, tok := range strings.FieldsFunc(seg, func(r rune) bool { return r == '-' || r == '_' }) {
			switch tok {
			case "example", "examples", "sample", "samples", "demo", "demos":
				if tok != seg {
					return true
				}
			}
		}
	}
	return false
}
