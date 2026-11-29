// Package cfamily decides which files are C or C++ and whether a repository's names
// make it a C/C++ project. The C/C++ extractor detects by it, and the Swift
// extractor asks it which SwiftPM targets that extractor gives a module.
package cfamily

import (
	"path"
	"strings"

	"github.com/enola-labs/enola/internal/extractors/detectnames"
)

// IsCpp reports whether a filename has a C++-only source or header extension.
func IsCpp(name string) bool {
	if path.Ext(name) == ".C" { // ".C" (capital) is C++ by convention
		return true
	}
	switch strings.ToLower(path.Ext(name)) {
	case ".cpp", ".cc", ".cxx", ".c++", ".hpp", ".hxx", ".hh", ".h++", ".inl", ".ipp", ".tpp":
		return true
	}
	return false
}

// IsHeader reports whether a filename is a (possibly C) header.
func IsHeader(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".h", ".hpp", ".hxx", ".hh", ".h++", ".inl", ".ipp", ".tpp":
		return true
	}
	return false
}

// IsC reports whether a filename is a pure-C source (.c).
func IsC(name string) bool { return strings.ToLower(path.Ext(name)) == ".c" }

// IsBareHeader reports whether a filename is a .h, C or C++ by its directory.
func IsBareHeader(name string) bool { return strings.ToLower(path.Ext(name)) == ".h" }

// IsMetal reports whether a filename is a Metal Shading Language source. It is no
// part of Detect: shaders do not make a repository a C project.
func IsMetal(name string) bool { return strings.ToLower(path.Ext(name)) == ".metal" }

// IsBuildFile reports whether a filename is a build file that, beside any header,
// makes a repository a C/C++ project.
func IsBuildFile(name string) bool {
	return name == "CMakeLists.txt" || name == "Makefile" ||
		name == "meson.build" || strings.HasSuffix(name, ".vcxproj")
}

// Detect reports whether repo-relative names make a C/C++ project: a C source or a
// C++ file is decisive, and a build file plus any header is accepted. A bare .h
// alone is not a signal, which would false-positive on repositories that merely
// vendor a header.
func Detect(files []string) bool {
	hasBuildFile, hasHeader := false, false
	for _, rel := range files {
		// Build output holds generated and copied sources. The old shallow walk could
		// not reach most of it and so never had to say this; a full name set does.
		if detectnames.HasAnySegment(rel, "build", "out", "cmake-build-debug", "cmake-build-release") {
			continue
		}
		name := detectnames.Base(rel)
		switch {
		case IsC(name), IsCpp(name):
			return true
		case IsHeader(name):
			hasHeader = true
		case IsBuildFile(name):
			hasBuildFile = true
		}
	}
	return hasBuildFile && hasHeader
}
