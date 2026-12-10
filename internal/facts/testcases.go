package facts

import (
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// PropTestCases is the prop on a Go test_ref listing the file's top-level declarations
// as test selection needs them, one TestCase each, encoded by TestCase.String.
const PropTestCases = "test_cases"

// PropTestPackage is the prop on a Go test_ref naming the package its file declares
// ("svc" or "svc_test"): helpers are shared within one package of a directory.
const PropTestPackage = "test_package"

// Kinds of TestCase.
const (
	TestCaseTest    = 't' // a function `go test -run` selects: Test, Benchmark, Fuzz, Example
	TestCaseHelper  = 'f' // any other function, reached through the tests that name it
	TestCaseMethod  = 'm' // a method, which tests anywhere in the package may call
	TestCasePackage = 'p' // init, TestMain or a var initializer: runs for every test
)

// TestCase is one top-level declaration of a Go test file: what it calls, as indexes
// into the test_ref's relations, and the same-package helper functions it names.
type TestCase struct {
	Kind byte
	Name string
	Rels []int
	Refs []string
}

// String encodes a TestCase as "kind name rels refs", a list written "-" when empty.
func (c TestCase) String() string {
	rels := make([]string, len(c.Rels))
	for i, r := range c.Rels {
		rels[i] = strconv.Itoa(r)
	}
	list := func(s []string) string {
		if len(s) == 0 {
			return "-"
		}
		return strings.Join(s, ",")
	}
	return string(c.Kind) + " " + c.Name + " " + list(rels) + " " + list(c.Refs)
}

// TestCases decodes a test_ref's PropTestCases; nil when it has none.
func TestCases(f Fact) []TestCase {
	var out []TestCase
	for _, s := range f.PropStrings(PropTestCases) {
		parts := strings.Fields(s)
		if len(parts) != 4 || len(parts[0]) != 1 {
			continue
		}
		c := TestCase{Kind: parts[0][0], Name: parts[1]}
		if parts[2] != "-" {
			for _, r := range strings.Split(parts[2], ",") {
				if n, err := strconv.Atoi(r); err == nil {
					c.Rels = append(c.Rels, n)
				}
			}
		}
		if parts[3] != "-" {
			c.Refs = strings.Split(parts[3], ",")
		}
		out = append(out, c)
	}
	return out
}

// IsGoTestFunc reports whether name is a function `go test` runs on its own: Test,
// Benchmark, Fuzz or Example, then nothing or a character that is not a lower-case
// letter. TestMain runs the package's tests rather than being one.
func IsGoTestFunc(name string) bool {
	if name == "TestMain" {
		return false
	}
	for _, prefix := range []string{"Test", "Benchmark", "Fuzz", "Example"} {
		if rest, ok := strings.CutPrefix(name, prefix); ok {
			if rest == "" {
				return true
			}
			r, _ := utf8.DecodeRuneInString(rest)
			return !unicode.IsLower(r)
		}
	}
	return false
}
