package facts

import (
	"path/filepath"
	"strings"
)

// testSegments are path segments that mark a test or test-support tree: test
// sources, and the mock/fixture/helper packages that exist only to serve them.
// Membership is an exact, case-sensitive segment match.
//
// These carry the weight of the predicate. Every language enola supports puts its
// tests in a tool-enforced directory — an Xcode test target (Tests/, Mocks/), a
// Gradle source set (src/test/, src/androidTest/, and the KMP per-target trees),
// a pytest/rspec tree, a Jest __tests__/ — so the directory is the reliable signal
// and the filename is not. See IsTestPath for why that distinction matters.
var testSegments = map[string]bool{
	"test": true, "tests": true, "testing": true,
	"testutil": true, "testutils": true, "testdata": true,
	"integrationTests": true, "integration_tests": true, "integration-tests": true,
	"e2eTests": true, "e2e_tests": true, "e2e-tests": true,
	"type-tests": true,
	"mock":       true, "mocks": true,
	"fixture": true, "fixtures": true,
	"spec": true, "specs": true,
	// Xcode names a test target's tree `Tests` and its mock tree `Mocks`; Jest and
	// Next.js colocate specs in `__tests__`. The match is case-sensitive, so the
	// lowercase entries above do not cover them.
	"__tests__": true,
	// Jest's dunder form of fixtures. Across the corpus all 69 such directories hold
	// test data (integration-test apps, mocks, *.fixture.ts), and the one repository
	// with most of them excludes `**/__fixtures__` from every package it publishes.
	"__fixtures__": true,
	"Tests":        true, "Mocks": true,
	// Gradle instrumented tests and the Kotlin-Multiplatform per-target test trees.
	// The plain `test` segment above already covers local JVM unit tests.
	"androidTest": true, "commonTest": true, "jvmTest": true,
	"iosTest": true, "nativeTest": true,
	// Python shared test-support trees.
	"tests_common": true, "test_utils": true,
	// Cargo builds `benches/` as bench targets, which is this list's admission rule:
	// the directory is enforced by the tool rather than merely conventional. Rust's
	// `tests/` tree is already covered by the `tests` segment above. Measured on
	// tokio, where 11 of 43 high-severity performance findings were loops inside
	// benchmarks — a benchmark iterates by definition, so a loop there is the point
	// rather than a finding.
	"benches": true,
	// Browser end-to-end suites: the directory Cypress creates and reads by default,
	// the one the Angular CLI and Nx generate, and the one Playwright suites are kept
	// in. Across the 95-repository corpus every directory of these three names (77)
	// holds an end-to-end suite, its support code or its config; none is production.
	"e2e": true, "cypress": true, "playwright": true,
}

// testProjectSuffixes end a directory name that is a whole end-to-end project, the
// form Nx generates beside each application (`apps/shop-e2e`) and its Playwright
// and Cypress variants (`projects/demo-playwright`, `storefrontapp-e2e-cypress`).
// The suffix is a separate '-' token, so `pre2e` or `cypresslike` do not match.
//
// `-tests` names a test project the same way (pekko's http-compatibility-tests,
// airflow's kubernetes-tests, vscode's vscode-api-tests). Across the corpus every
// code file under a directory so named, about 1,400 in 40 directories, is a test,
// a fixture or a test runner. The `_tests` form is left out: it also names
// production tooling (a `predictive_tests` library that picks which tests to run).
var testProjectSuffixes = []string{"-e2e", "-cypress", "-playwright", "-tests"}

// testSupportTargetSuffixes end the name of a Swift package target that holds test
// support, checked only directly under `Sources/` (isSPMTestSupportTarget).
var testSupportTargetSuffixes = []string{"Testing", "TestHelpers", "TestSupport", "TestUtils"}

// isSPMTestSupportTarget reports a Swift package target, a directory directly under
// Sources/, whose name says it is test support: VaporTesting, LibraryTestHelpers,
// or TestHelpers alone. SwiftPM builds such a target as a library only test targets
// (or a package's own users' tests) depend on. Across the corpus the rule claims 37
// files in 9 targets of three repositories, all test support. The same suffix
// elsewhere is production: Roslyn's UnitTesting and LoadTesting features, Avalonia's
// HitTesting, which is why the rule is scoped to Sources/.
//
// A target the manifest places elsewhere (`path: "Sources/Support/LibTestSupport"`)
// is judged by IsSPMTestSupportTargetName where the manifest is read: its module
// carries module_role=test.
func isSPMTestSupportTarget(prev, seg string) bool {
	return prev == "Sources" && IsSPMTestSupportTargetName(seg)
}

// IsSPMTestSupportTargetName reports a SwiftPM target name that says the target is
// test support: VaporTesting, LibraryTestHelpers, TestHelpers alone. "Testing"
// alone is not: it is a production feature name elsewhere.
func IsSPMTestSupportTargetName(seg string) bool {
	for _, suf := range testSupportTargetSuffixes {
		if seg == suf && suf != "Testing" {
			return true
		}
		if head, ok := strings.CutSuffix(seg, suf); ok && head != "" && head[0] >= 'A' && head[0] <= 'Z' {
			return true
		}
	}
	return false
}

// goTestHelperFiles are the names Go code gives a file of test helpers that must
// not be a _test.go file, because another package's tests import them, or because a
// _test.go file of one package cannot be shared with another (gin's test_helpers.go,
// kubernetes' test_utils.go). Across the corpus 17 files carry one of these names
// and every one serves tests: nothing outside a test or another test helper calls
// them. Names that merely contain "mock" are deliberately absent: go-sqlite3's
// static_mock.go is its production build without cgo.
var goTestHelperFiles = map[string]bool{
	"test_helpers.go": true, "test_helper.go": true, "testhelpers.go": true, "testhelper.go": true,
	"test_utils.go": true, "test_util.go": true, "testutils.go": true, "testutil.go": true,
}

// isGoTestPackageDir reports a Go package named after the package it serves plus
// "test", the standard library's httptest and iotest convention: zap/zaptest,
// trace/tracetest, user/usertest, spiffe/spiffetest. Across the corpus the rule
// claims 32 directories, every one fakes, recorders or assertion helpers for tests.
// Requiring the parent's name keeps `latest` (under api/), `ctbattest` (under
// certificates/) and `devtest` (under web/) production, as they are.
func isGoTestPackageDir(parent, dir string) bool {
	return parent != "" && dir == parent+"test"
}

// testFileSuffixes are the filename conventions safe enough to trust on their own,
// for the languages whose tests are genuinely colocated with production source:
// Go's `_test.go` (reserved by the compiler — a production file cannot be named
// this), RSpec's `*_spec.rb`, and the dotted Jest/Vitest
// forms, which really do appear outside a test tree (`cypress/e2e/explore/
// chart.test.js` on python/superset is one).
//
// Several sibling conventions are deliberately ABSENT. The criterion is empirical:
// a filename rule is dropped when, measured across the corpus, the files it
// uniquely claims — the ones no directory segment already covers — are ALL
// production code. Each of these was:
//
//   - Swift `Tests.swift`/`Test.swift` and Kotlin `Test.kt`/`Tests.kt`/`Spec.kt`.
//     On a large iOS app they matched 402 files, 393 already covered by a segment,
//     and all 9 of the remainder were production A/B-test features
//     (`FeatureRolloutABTest.swift`, `Tracking+ExperimentABTest.swift`, …). On
//     a large Android app: 261 matched, 260 already covered, the 1 remainder a
//     production model (`api/…/model/ABTest.kt`). Neither SPM nor Gradle will build
//     a test from a production target, so the real tests are always in the test
//     tree and these rules had no true positives to contribute.
//   - Ruby `_test.rb`. Across the whole corpus it uniquely claimed exactly one
//     file: `app/jobs/notification/finish_experiment_ab_test.rb` — the
//     production ActiveJob that the identically-shaped `**/*_test.rb` ignore glob
//     once deleted from the graph outright, and which is why that glob is now
//     directory-scoped. Minitest files live in `test/`, which the segments claim.
//   - pytest's `test_*.py` PREFIX. It uniquely claimed three files on
//     python/superset and all three were production commands that *test a database
//     connection*: `superset/cli/test_db.py`, `superset/cli/test_loaders.py`,
//     `superset/commands/database/test_connection.py`.
//   - pytest's `*_test.py` SUFFIX, for the same reason. Outside a test tree it
//     claimed 27 files across the corpus. 9 were production: three modules of a
//     "test connection" feature (`models/connection_test.py`,
//     `executors/workloads/connection_test.py`,
//     `api_fastapi/execution_api/datamodels/connection_test.py`), two shipped
//     example DAGs and four scripts and demos. The other 18 were unittest
//     files beside build tooling in repositories that are not Python projects. A
//     content rule cannot separate them either: the production workload module
//     declares `class TestConnection`. The default ignore globs never matched the
//     suffix, so these files were indexed as production all along; the predicate
//     now agrees with the globs.
//
// The rule that survives is: a name that merely LOOKS like a test is production.
// Erring this way costs at worst a false negative (a stray colocated test rated as
// production, which shows up as noise); erring the other way silently removes
// production code from the analysis, which is strictly worse and much harder to
// notice. It is the same reason ModuleRoleForPath matches whole '-'/'_' tokens
// rather than substrings.
//
// Residual risk, recorded honestly: `_spec.rb` has the same theoretical
// collision as `_test.rb` (a production `feature_ab_spec.rb`), but no such file
// exists on the corpus. If one ever turns up, it goes the way of `_test.rb` and
// `_test.py`.
var testFileSuffixes = []string{
	"_test.go",
	"_spec.rb",
	".test.ts", ".test.tsx", ".spec.ts", ".spec.tsx",
	".test.js", ".test.jsx", ".spec.js", ".spec.jsx", ".test.mjs", ".spec.mjs", ".test.cjs", ".spec.cjs",
	// End-to-end suites. `.e2e-spec.ts` is what the Nest CLI generates and what its
	// jest-e2e config matches (testRegex ".e2e-spec.ts$"); `.e2e.ts` is the
	// Playwright/Cypress convention. Both are tool-enforced, which is this list's
	// admission rule — and neither is reachable by the `.spec.ts`/`.test.ts` entries
	// above, because those require a leading dot the hyphenated form does not have.
	// Without them a NestJS API's e2e suite reads as production HTTP-client code:
	// on one real NestJS API that was 500+ supertest calls turned into client routes,
	// which fabricated a cross-repo dependency edge out of test traffic.
	".e2e-spec.ts", ".e2e-spec.tsx", ".e2e.ts", ".e2e.tsx",
	// Cypress specs, end-to-end and component (`Button.cy.tsx` beside Button.tsx):
	// the suffix the runner discovers, so, like `.e2e.ts`, tool-enforced.
	".cy.ts", ".cy.tsx", ".cy.js", ".cy.jsx",
	// C and C++ gtest-style tests beside the code they test (Chromium, Flutter's
	// engine, the Dart VM): `foo_unittest(s).cc`, `foo_test(s).cc`. Across the
	// corpus the rule matched 679 files; 587 no directory segment claims, all in
	// three repositories' trees, and every one read as test code: 566 use a test
	// framework (TEST, TEST_F, VM_UNIT_TEST_CASE, gtest), the other 21 are test
	// runners, assembler test generators, the test fixtures' shared setup or a
	// library's example test drivers. A production file named this way would
	// belong in this note as `_test.rb` is above.
	"_unittest.cc", "_unittests.cc", "_test.cc", "_tests.cc",
	"_unittest.cpp", "_unittests.cpp", "_test.cpp", "_tests.cpp",
	"_unittest.cxx", "_unittests.cxx", "_test.cxx", "_tests.cxx",
	"_unittest.mm", "_unittests.mm", "_test.mm", "_tests.mm",
}

// testRunnerConfigs are the config files a browser-test runner loads. Cypress runs
// its node events (seeding, tasks, plugins) from cypress.config.*, so an HTTP call
// written there is test setup, not a request the application makes.
var testRunnerConfigs = map[string]bool{
	"cypress.config.ts": true, "cypress.config.js": true, "cypress.config.mjs": true, "cypress.config.cjs": true,
	"playwright.config.ts": true, "playwright.config.js": true, "playwright.config.mjs": true,
}

// IsTestSourceSet reports whether segs[i] names a Gradle test source set: a
// directory directly under `src/` whose name is a lowercase identifier ending in
// `Test` (src/androidHostTest, src/androidDeviceTest, src/jsTest, src/linuxX64Test).
// Kotlin Multiplatform names a target's test set `<target>Test`, and the Android
// plugin names its host and device tests the same way, so the list of targets need
// not be kept here.
func IsTestSourceSet(segs []string, i int) bool {
	return i > 0 && isTestSourceSetSeg(segs[i-1], segs[i])
}

// isCompoundMocksSeg reports a directory named like Xcode's `Mocks` with a word
// before it: CustomMocks, SharedMocks, GeneratedMocks, JSONMocks. Swift projects
// keep fakes there, inside or beside the production target, and import them
// only from tests.
func isCompoundMocksSeg(seg string) bool {
	head, ok := strings.CutSuffix(seg, "Mocks")
	return ok && head != "" && head[0] >= 'A' && head[0] <= 'Z'
}

// isCompoundTestsSeg reports a directory named like Xcode's test target, a word
// followed by Tests: MyAppTests, MyAppUITests, NetworkingTests. Xcode generates the
// test targets of an app named MyApp as MyAppTests/ and MyAppUITests/ beside it.
// The head must start in upper case, as Mocks' does above.
func isCompoundTestsSeg(seg string) bool {
	head, ok := strings.CutSuffix(seg, "Tests")
	return ok && head != "" && head[0] >= 'A' && head[0] <= 'Z'
}

// isTestSourceSetSeg is IsTestSourceSet for a segment and the one before it.
func isTestSourceSetSeg(prev, seg string) bool {
	if prev != "src" {
		return false
	}
	// Gradle's java-test-fixtures plugin: fakes and builders shared by tests.
	if seg == "testFixtures" {
		return true
	}
	// The Android plugin's per-variant test sets: test<Variant> and
	// androidTest<Variant> (src/testDemo, src/testDemoDebug, src/androidTestProd).
	// Gradle capitalises the variant, so src/testable stays production.
	if isVariantOf(seg, "test") || isVariantOf(seg, "androidTest") {
		return true
	}
	name, ok := strings.CutSuffix(seg, "Test")
	if !ok || name == "" || seg[0] < 'a' || seg[0] > 'z' {
		return false
	}
	return !strings.ContainsFunc(name, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9')
	})
}

// isVariantOf reports whether seg is a Gradle source set named set followed by a
// capitalised variant name of letters and digits: testDemo for set "test".
func isVariantOf(seg, set string) bool {
	variant, ok := strings.CutPrefix(seg, set)
	if !ok || variant == "" || variant[0] < 'A' || variant[0] > 'Z' {
		return false
	}
	return !strings.ContainsFunc(variant, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9')
	})
}

// testSupportTokens name what a test-support module holds. IsTestSupportModule pairs
// one of them with a test token.
var testSupportTokens = []string{
	"support", "utils", "util", "helpers", "helper",
	"fixtures", "fixture", "common", "shared", "lib",
	"kit", "tools",
}

// IsTestSupportModule reports whether a directory name is a test-support module:
// its '-'/'_' tokens include a test word and a support word (okhttp-testing-support,
// core-test-utils, dubbo-test-common). Across the corpus every directory named this
// way, 30 of them, serves tests; a test word alone is left to ModuleRoleForPath,
// since `ab-testing` can be a production feature.
func IsTestSupportModule(seg string) bool {
	// IsTestPath runs this on every segment of every path it is asked about, so
	// it allocates nothing: most segments have no separator and return at once,
	// and the tokens are compared in place.
	if !strings.ContainsAny(seg, "-_") {
		return false
	}
	var test, support bool
	for rest := seg; rest != ""; {
		tok := rest
		if i := strings.IndexAny(rest, "-_"); i >= 0 {
			tok, rest = rest[:i], rest[i+1:]
		} else {
			rest = ""
		}
		switch {
		case strings.EqualFold(tok, "test") || strings.EqualFold(tok, "tests") || strings.EqualFold(tok, "testing"):
			test = true
		case isTestSupportToken(tok):
			support = true
		}
	}
	return test && support
}

// isTestSupportToken reports whether tok, in any case, is one of testSupportTokens.
// A slice, not a map: ranging over a map starts a randomized iterator on every call,
// and this runs once per '-'/'_' token of every path segment.
func isTestSupportToken(tok string) bool {
	for _, t := range testSupportTokens {
		if strings.EqualFold(tok, t) {
			return true
		}
	}
	return false
}

// IsTestPath reports whether a repo-relative path is test or test-support code.
//
// This is the single definition. The dead-code detector (which must not offer an
// XCTest helper as a deletion candidate), the performance analyzer (whose findings
// on test code are not actionable) and the god-class/hotspots explainers (which
// must not rank a test assertion helper as the repo's most central symbol) all
// classify through here. They previously carried three separate copies that had
// drifted apart in both directions, and a fourth consumer had no path check at all.
//
// Conservative by construction: an exact directory-segment match, or a filename
// convention that a tool enforces. A name that merely *looks* like a test —
// `ABTest.swift`, `test_job.rb`, `contest/`, `latest/` — is production code and
// stays in the graph.
func IsTestPath(p string) bool { return isTestPath(p, true) }

// IsTestPathBelow is IsTestPath for a path below root, the directory of a project that is
// not a test project. A test project is a directory named with Tests (MyApp.UITests), so
// one inside a project is that project's own code: Commands/WebTests beside Commands/Alerts.
func IsTestPathBelow(root, p string) bool {
	rest, ok := strings.CutPrefix(p, root+"/")
	if !ok {
		return IsTestPath(p)
	}
	return isTestPath(root, true) || isTestPath(rest, false)
}

// isTestPath is IsTestPath, with the rule on a directory's Tests suffix when suffixed.
func isTestPath(p string, suffixed bool) bool {
	if p == "" {
		return false
	}
	p = filepath.ToSlash(p)
	// Walk the segments in place rather than splitting: every analysis pass asks this
	// of every fact's file, and the split was most of the cost.
	prev, prevDir, base := "", "", p
	for rest, first := p, true; ; first = false {
		seg := rest
		i := strings.IndexByte(rest, '/')
		if i >= 0 {
			seg, rest = rest[:i], rest[i+1:]
		}
		if testSegments[seg] || (!first && isTestSourceSetSeg(prev, seg)) || IsTestSupportModule(seg) ||
			isCompoundMocksSeg(seg) || suffixed && isCompoundTestsSeg(seg) ||
			(!first && isSPMTestSupportTarget(prev, seg)) || (prev == "src" && seg == "Testing") {
			return true
		}
		for _, suf := range testProjectSuffixes {
			if strings.HasSuffix(seg, suf) && len(seg) > len(suf) {
				return true
			}
		}
		if i < 0 {
			base = seg
			break
		}
		prevDir, prev = prev, seg
	}
	if strings.HasSuffix(base, ".go") && (goTestHelperFiles[base] || isGoTestPackageDir(prevDir, prev)) {
		return true
	}
	for _, suf := range testFileSuffixes {
		if strings.HasSuffix(base, suf) {
			return true
		}
	}
	// conftest.py is pytest's plugin/config file: the name is exact and reserved by
	// the runner, so unlike the `test_*.py` discovery prefix it cannot collide with
	// a production module.
	return base == "conftest.py" || testRunnerConfigs[base]
}
