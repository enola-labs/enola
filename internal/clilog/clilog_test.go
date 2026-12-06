package clilog

import (
	"bytes"
	"errors"
	"log"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// reset puts the package back to a run that never called Quiet.
func reset(t *testing.T) {
	t.Helper()
	mu.Lock()
	q, verbose = nil, false
	mu.Unlock()
	t.Cleanup(func() {
		mu.Lock()
		q, verbose = nil, false
		mu.Unlock()
		log.SetOutput(os.Stderr)
	})
}

func TestVerboseLeavesTheLoggerAlone(t *testing.T) {
	reset(t)
	var buf bytes.Buffer
	log.SetOutput(&buf)
	SetVerbose(true)
	install(&buf, false)
	log.Printf("[engine] running extractor: go")
	Warnf("[ts-extractor] cannot parse %s", "a.ts")
	FlushWarnings()
	got := buf.String()
	if !strings.Contains(got, "[engine] running extractor: go") || !strings.Contains(got, "[ts-extractor] cannot parse a.ts") || strings.Contains(got, "Warnings") {
		t.Fatalf("verbose output changed:\n%s", got)
	}
}

func TestQuietBuffersTaggedAndPassesUntagged(t *testing.T) {
	reset(t)
	var buf bytes.Buffer
	install(&buf, false)
	log.Printf("[engine] running extractor: go")
	log.Printf("warning: failed to write global receipt")
	got := buf.String()
	if strings.Contains(got, "[engine]") {
		t.Fatalf("tagged line reached the screen:\n%s", got)
	}
	if !strings.Contains(got, "warning: failed to write global receipt") {
		t.Fatalf("untagged line was swallowed:\n%s", got)
	}
}

func TestWarningsAreDeduplicatedByFormat(t *testing.T) {
	reset(t)
	var buf bytes.Buffer
	install(&buf, false)
	Status("Indexing")
	buf.Reset()
	for _, f := range []string{"a.rb", "b.rb", "c.rb"} {
		Warnf("[ruby-extractor] cannot parse %s", f)
	}
	Warnf("[providers] rubydex missing")
	if buf.Len() != 0 {
		t.Fatalf("warnings printed before the flush:\n%s", buf.String())
	}
	FlushWarnings()
	want := "\nWarnings (4):\n  [ruby-extractor] cannot parse a.rb (and 2 more like it)\n  [providers] rubydex missing\n"
	if buf.String() != want {
		t.Fatalf("got:\n%q\nwant:\n%q", buf.String(), want)
	}
	buf.Reset()
	FlushWarnings()
	if buf.Len() != 0 {
		t.Fatalf("flushed twice:\n%s", buf.String())
	}
}

func TestTailKeepsTheLastLines(t *testing.T) {
	reset(t)
	install(&bytes.Buffer{}, false)
	for i := 0; i < tailLines+5; i++ {
		log.Printf("[engine] step %d", i)
	}
	mu.Lock()
	tail := q.tail()
	mu.Unlock()
	if len(tail) != tailLines || !strings.HasSuffix(tail[0], "step 5") || !strings.HasSuffix(tail[len(tail)-1], "step 34") {
		t.Fatalf("tail = %v … %v (%d)", tail[0], tail[len(tail)-1], len(tail))
	}
}

func TestStatusOnATerminalIsRedrawnAroundMessages(t *testing.T) {
	reset(t)
	var buf bytes.Buffer
	install(&buf, true)
	mu.Lock()
	q.width = 80
	mu.Unlock()
	Status("Indexing augur")
	log.Printf("note to the user")
	Done()
	got := buf.String()
	if !strings.HasPrefix(got, "⠋ Indexing augur\r\033[K") || !strings.Contains(got, "note to the user\n⠋ Indexing augur\r\033[K") {
		t.Fatalf("got %q", got)
	}
	mu.Lock()
	stopped := q.stop == nil
	mu.Unlock()
	if !stopped {
		t.Fatal("Done left the ticker running")
	}
}

func TestStatusLineFitsTheTerminal(t *testing.T) {
	reset(t)
	install(&bytes.Buffer{}, true)
	mu.Lock()
	q.width = 20
	mu.Unlock()
	Status("Analyzing a cluster of 23 repositories …")
	Update("5/23 extracted · payments-api: extracting 120/4000 files")
	mu.Lock()
	line := q.line()
	mu.Unlock()
	Done()
	if n := len([]rune(line)); n != 19 || !strings.HasSuffix(line, "…") {
		t.Fatalf("line %q is %d runes, want 19 ending in …", line, n)
	}
}

func TestUpdateOffATerminalPrintsNothing(t *testing.T) {
	reset(t)
	var buf bytes.Buffer
	install(&buf, false)
	Status("Indexing augur")
	Update("extracting 1/2 files")
	Done()
	if buf.String() != "Indexing augur\n" {
		t.Fatalf("got %q", buf.String())
	}
}

func TestStatusOffATerminalPrintsLines(t *testing.T) {
	reset(t)
	var buf bytes.Buffer
	install(&buf, false)
	Status("Indexing %d repositories", 3)
	Done()
	if buf.String() != "Indexing 3 repositories\n" {
		t.Fatalf("got %q", buf.String())
	}
}

// TestFatalfPrintsWarningsTailAndHint runs Fatalf in a child process, since it exits.
func TestFatalfPrintsWarningsTailAndHint(t *testing.T) {
	if os.Getenv("CLILOG_FATAL_CHILD") == "1" {
		install(os.Stderr, false)
		Status("Indexing")
		log.Printf("[engine] running extractor: go")
		Warnf("[go-extractor] skipped %s", "x.go")
		SetFatalNote(func() string { return "enola v9.9.9 is available" })
		Fatalf("extraction failed: %s", "boom")
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestFatalfPrintsWarningsTailAndHint$")
	cmd.Env = append(os.Environ(), "CLILOG_FATAL_CHILD=1")
	out, err := cmd.CombinedOutput()
	if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 1 {
		t.Fatalf("exit = %v, want 1\n%s", err, out)
	}
	got := string(out)
	for _, want := range []string{
		"Warnings (1):\n  [go-extractor] skipped x.go\n",
		"Last 2 lines of the pipeline log (all of it with --verbose):\n",
		"[engine] running extractor: go\n",
		"extraction failed: boom\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Index(got, "enola v9.9.9 is available") < strings.Index(got, "extraction failed") {
		t.Errorf("the note should follow the error it annotates:\n%s", got)
	}
	if strings.Index(got, "extraction failed") < strings.Index(got, "Last 2 lines") {
		t.Errorf("the error should come after the tail, last on screen:\n%s", got)
	}
}

func TestWarningsOutsideAStatusPrintAtOnce(t *testing.T) {
	reset(t)
	var buf bytes.Buffer
	install(&buf, false)
	Warnf("[history] warning: could not record history: %s", "disk full")
	if buf.String() != "[history] warning: could not record history: disk full\n" {
		t.Fatalf("got %q", buf.String())
	}
	buf.Reset()
	FlushWarnings()
	if buf.Len() != 0 {
		t.Fatalf("printed twice: %q", buf.String())
	}
}

func TestNoTailBeforeARunStarts(t *testing.T) {
	reset(t)
	var buf bytes.Buffer
	install(&buf, false)
	log.Printf("[bootstrap] loaded config")
	Failing()
	if buf.Len() != 0 {
		t.Fatalf("a usage error printed the log: %q", buf.String())
	}
}

func TestTailOnlyForAFailedStep(t *testing.T) {
	reset(t)
	var buf bytes.Buffer
	install(&buf, false)
	Status("Checking")
	log.Printf("[engine] running extractor: go")
	End(nil)
	buf.Reset()
	Failing() // a missing baseline, after a snapshot that succeeded
	if buf.Len() != 0 {
		t.Fatalf("printed the log of a step that succeeded: %q", buf.String())
	}
	Status("Checking")
	End(errors.New("boom"))
	Failing()
	if !strings.Contains(buf.String(), "[engine] running extractor: go") {
		t.Fatalf("no log for the step that failed: %q", buf.String())
	}
}
