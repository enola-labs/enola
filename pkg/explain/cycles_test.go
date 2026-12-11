package explain

import (
	"strings"
	"testing"
)

func reportOf(titles ...string) *Report {
	r := &Report{}
	for _, t := range titles {
		r.Cycles++
		r.addCycle(t)
	}
	return r
}

// One tangle of 13 directories with no file cycle was summarised as "13 circular
// dependencies ... none of them can be changed or tested on its own": thirteen
// problems, of the worst kind. It is one group, and nothing loops at load time.
func TestCycleSentence_OneTangleNoFileCycle(t *testing.T) {
	got := cycleSentence(reportOf("Cyclic dependency detected (13 directories, no file cycle)"))
	for _, want := range []string{"1 circular dependency", "a group of 13 directories", "No file imports itself back"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q lacks %q", got, want)
		}
	}
	if strings.Contains(got, "tested on its own") {
		t.Errorf("%q claims more than a cycle without a file cycle supports", got)
	}
}

func TestCycleSentence_SomeWithFileCycles(t *testing.T) {
	r := reportOf(
		"Cyclic dependency detected (454 directories, file cycle)",
		"Cyclic dependency detected (2 directories, no file cycle)",
		"Cyclic dependency detected (3 directories, no file cycle)",
	)
	if r.CycleMembers != 459 || r.FileCycles != 1 || r.CycleFilesMeasured != 3 {
		t.Fatalf("members %d, file cycles %d of %d measured; want 459, 1 of 3", r.CycleMembers, r.FileCycles, r.CycleFilesMeasured)
	}
	got := cycleSentence(r)
	for _, want := range []string{"3 circular dependencies", "459 directories in all", "In 1 of them files import each other"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q lacks %q", got, want)
		}
	}
}

func TestCycleSentence_AllWithFileCycles(t *testing.T) {
	got := cycleSentence(reportOf("Cyclic dependency detected (2 directories, file cycle)"))
	if !strings.Contains(got, "in a loop behind it,") {
		t.Errorf("%q", got)
	}
}

// Where files were not checked the title has no suffix, and the sentence claims
// nothing about them either way.
func TestCycleSentence_FilesNotMeasured(t *testing.T) {
	r := reportOf("Cyclic dependency detected (4 packages)")
	if r.CycleFilesMeasured != 0 || r.CycleLevel != "packages" {
		t.Fatalf("measured %d, level %q", r.CycleFilesMeasured, r.CycleLevel)
	}
	got := cycleSentence(r)
	if strings.Contains(got, "No file") || strings.Contains(got, "files import") {
		t.Errorf("%q says something about files nobody checked", got)
	}
}
