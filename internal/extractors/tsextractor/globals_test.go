package tsextractor

import (
	"context"
	"slices"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// A bare call to a language, browser or test-runner global is no declaration of the
// caller's directory, so it gets no relation; one the file declares itself is its own.
func TestGlobalsAreNotTheDirectorys(t *testing.T) {
	ff := extractTSRepo(t, map[string]string{
		"package.json": `{"name":"web","dependencies":{"react":"18"}}`,
		"src/a.ts": `import { useState } from "react";
export function f() {
  const [a] = useState(1);
  setTimeout(() => {}, 1);
  return String(a) + encodeURIComponent("x") + format(a);
}
function format(x: number) { return Number(x).toFixed(1); }
function Number(x: number) { return x; }
`,
	})
	got := relsByKindTS(tsSym(t, ff, "src.f"), facts.RelCalls)
	slices.Sort(got)
	if want := []string{"react.useState", "src.format"}; !slices.Equal(got, want) {
		t.Errorf("f calls %q, want %q", got, want)
	}
	if got := relsByKindTS(tsSym(t, ff, "src.format"), facts.RelCalls); !slices.Equal(got, []string{"src.Number"}) {
		t.Errorf("format calls %q, want the file's own Number", got)
	}
	for _, f := range ff {
		if f.Kind != facts.KindFileRef {
			continue
		}
		for _, r := range f.Relations {
			if r.Target == "src.setTimeout" || r.Target == "src.String" {
				t.Errorf("file ref %s calls %s", f.Name, r.Target)
			}
		}
	}
}

func TestTestRunnerGlobalsAreNotTheDirectorys(t *testing.T) {
	files := map[string]string{
		"src/util.ts":      `export function f() { return 1 }`,
		"src/util.test.ts": "import { f } from './util'\ndescribe('f', () => { it('works', () => { expect(f()).toBe(1) }) })\ntest('again', () => f())\n",
	}
	dir := setupTSProject(t, files, false)
	ff, err := New().ExtractTestRefs(context.Background(), dir, []string{"src/util.test.ts"}, []string{"src/util.ts"})
	if err != nil {
		t.Fatal(err)
	}
	got := testRefTargets(t, ff, "src/util.test.ts")
	if !got["src.f"] {
		t.Errorf("missing src.f; got %v", got)
	}
	for _, g := range []string{"src.describe", "src.it", "src.expect", "src.test"} {
		if got[g] {
			t.Errorf("test runner global as %s; got %v", g, got)
		}
	}
}

func relsByKindTS(f facts.Fact, kind string) []string {
	var out []string
	for _, r := range f.Relations {
		if r.Kind == kind {
			out = append(out, r.Target)
		}
	}
	return out
}

// A global called in a loop gets no edge, but the call is still in the loop: a
// request per file is what the performance analyzer looks for.
func TestGlobalCalledInALoopStaysInTheLoop(t *testing.T) {
	ff := extractTSRepo(t, map[string]string{
		"package.json": `{"name":"web"}`,
		"src/up.ts": `export async function upload(files: File[]) {
  return Promise.all(files.map(async (file) => {
    const res = await fetch("/api/files", { method: "POST", body: file });
    return res.json();
  }));
}
`,
	})
	up := tsSym(t, ff, "src.upload")
	if got := relsByKindTS(up, facts.RelCalls); slices.Contains(got, "fetch") || slices.Contains(got, "src.fetch") {
		t.Errorf("upload calls %q, want no edge to the global", got)
	}
	inLoop, _ := up.PropAny("calls_in_loop").([]string)
	if !slices.Contains(inLoop, "fetch") {
		t.Errorf("calls_in_loop %q, want fetch", inLoop)
	}
}
