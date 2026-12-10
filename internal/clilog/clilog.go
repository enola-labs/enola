// Package clilog decides what a command-line run of enola shows on stderr.
//
// The pipeline logs every step through the standard logger, tagged by the part
// that logged it ("[engine] running extractor: go"). That is the right record
// for someone debugging enola and noise for someone asking it a question, and on
// a cluster it runs to thousands of lines before the answer. So a CLI run is
// quiet unless --verbose asks otherwise:
//
//   - a tagged line goes to a ring buffer, not the screen, and the buffer's tail
//     is printed if the run fails;
//   - an untagged line is a message to the user and passes through;
//   - a warning logged with Warnf is collected, deduplicated by its format, and
//     printed once after the result.
//
// With --verbose, or when Quiet was never called (the MCP server, whose stderr is
// its log), nothing here changes a byte of what the logger writes.
//
// It depends on nothing of enola's, so every layer can log a warning through it.
package clilog

import (
	"fmt"
	"io"
	"log"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// tailLines is how much of the pipeline log a failed run prints.
const tailLines = 30

var (
	mu      sync.Mutex
	verbose bool
	q       *quietState // nil: today's behaviour, every line written as logged
)

// SetVerbose records that this run asked for the full pipeline log, which makes
// Quiet do nothing. The binary sets it from --verbose before anything else parses
// its arguments, so the flag means the same to every command.
func SetVerbose(v bool) {
	mu.Lock()
	defer mu.Unlock()
	verbose = v
}

// Quiet makes this run quiet, unless it is verbose: the standard logger writes
// through a filter onto out from here on. Calling it twice is harmless.
func Quiet(out *os.File) {
	install(out, isTerminal(out))
}

func install(out io.Writer, tty bool) {
	mu.Lock()
	defer mu.Unlock()
	if verbose || q != nil {
		return
	}
	q = &quietState{out: out, tty: tty, warnings: map[string]*warning{}}
	log.SetOutput(writer{})
}

// Active reports whether this run is quiet.
func Active() bool {
	mu.Lock()
	defer mu.Unlock()
	return q != nil
}

type warning struct {
	first string // the first message logged with this format
	count int
	order int
}

type quietState struct {
	out      io.Writer
	tty      bool
	ring     []string
	next     int
	full     bool
	warnings map[string]*warning
	status   string // the step on screen, drawn without a newline on a terminal
	detail   string // how far the step has got, from Update
	busy     bool   // a Status is current: warnings are collected, not printed
	failed   bool   // the last step Status named ended in an error: its log is worth showing
	started  time.Time
	frame    int
	stop     chan struct{} // closed by Done; the ticker redrawing the line stops
	width    int           // the terminal's, when a test fixes it
}

// logStamp is the standard logger's date and time prefix, the only flags enola
// sets on it. What follows it says whether the line is tagged.
var logStamp = regexp.MustCompile(`^\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2} `)

func tagged(line string) bool {
	return strings.HasPrefix(logStamp.ReplaceAllString(line, ""), "[")
}

// writer is what the standard logger writes to in a quiet run. The logger calls
// Write once per line, under its own lock.
type writer struct{}

func (writer) Write(p []byte) (int, error) {
	mu.Lock()
	defer mu.Unlock()
	if q == nil {
		return os.Stderr.Write(p)
	}
	line := string(p)
	if tagged(line) {
		q.remember(strings.TrimRight(line, "\n"))
		return len(p), nil
	}
	q.clearStatus()
	_, err := q.out.Write(p)
	q.drawStatus()
	return len(p), err
}

func (s *quietState) remember(line string) {
	if s.ring == nil {
		s.ring = make([]string, tailLines)
	}
	s.ring[s.next] = line
	s.next = (s.next + 1) % tailLines
	if s.next == 0 {
		s.full = true
	}
}

func (s *quietState) tail() []string {
	if !s.full {
		return append([]string(nil), s.ring[:s.next]...)
	}
	return append(append([]string(nil), s.ring[s.next:]...), s.ring[:s.next]...)
}

// Warnf logs a warning. In a quiet run, while a Status is current, it is collected
// instead, keyed by format so the same warning from twenty repositories is one
// line with a count, and printed by FlushWarnings; with no Status current it is
// printed at once. Otherwise it is log.Printf, byte for byte.
func Warnf(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	mu.Lock()
	if q == nil {
		mu.Unlock()
		_ = log.Output(2, msg)
		return
	}
	defer mu.Unlock()
	q.remember(msg)
	if !q.busy {
		// Nothing is running that could repeat it, and a command may exit before
		// anything would print what was collected.
		_, _ = fmt.Fprintln(q.out, msg)
		return
	}
	if w, ok := q.warnings[format]; ok {
		w.count++
		return
	}
	q.warnings[format] = &warning{first: msg, count: 1, order: len(q.warnings)}
}

// FlushWarnings prints the warnings a quiet run collected, each once, and forgets
// them. It prints nothing in a run that is not quiet: there they were logged as
// they happened.
func FlushWarnings() {
	mu.Lock()
	defer mu.Unlock()
	if q == nil {
		return
	}
	q.clearStatus()
	q.flushWarnings()
	q.drawStatus()
}

func (s *quietState) flushWarnings() {
	if len(s.warnings) == 0 {
		return
	}
	ws := make([]*warning, 0, len(s.warnings))
	total := 0
	for _, w := range s.warnings {
		ws = append(ws, w)
		total += w.count
	}
	sort.Slice(ws, func(i, j int) bool { return ws[i].order < ws[j].order })
	_, _ = fmt.Fprintf(s.out, "\nWarnings (%d):\n", total)
	for _, w := range ws {
		line := "  " + w.first
		if w.count > 1 {
			line += fmt.Sprintf(" (and %d more like it)", w.count-1)
		}
		_, _ = fmt.Fprintln(s.out, line)
	}
	s.warnings = map[string]*warning{}
}

// Status says what the run is doing. On a terminal it is one line, redrawn in
// place with a spinner and the time taken so far, and cleared by Done; elsewhere
// (CI, a pipe) each call prints a line, so a caller says only what is worth a
// line in a log. It prints nothing in a run that is not quiet, whose log already
// says it.
func Status(format string, args ...any) {
	mu.Lock()
	defer mu.Unlock()
	if q == nil {
		return
	}
	msg := fmt.Sprintf(format, args...)
	q.busy, q.failed = true, false
	if !q.tty {
		_, _ = fmt.Fprintln(q.out, msg)
		return
	}
	q.clearStatus()
	q.status, q.detail = msg, ""
	if q.stop == nil {
		q.started = time.Now()
		q.stop = make(chan struct{})
		go tick(q.stop)
	}
	q.drawStatus()
}

// Update says how far the step Status named has got. It is for a terminal only,
// where the line is redrawn at most ten times a second however often it is
// called; elsewhere it prints nothing, as a log has no use for every count.
func Update(format string, args ...any) {
	mu.Lock()
	defer mu.Unlock()
	if q == nil || !q.tty || q.status == "" {
		return
	}
	q.detail = fmt.Sprintf(format, args...)
}

// End clears the status line like Done, and records whether the step failed: a
// failure reported after it then shows the step's log.
func End(err error) {
	mu.Lock()
	defer mu.Unlock()
	if q == nil {
		return
	}
	q.endStatus()
	q.failed = err != nil
}

// Done clears the status line, before the result is printed.
func Done() {
	mu.Lock()
	defer mu.Unlock()
	if q == nil {
		return
	}
	q.endStatus()
}

func (s *quietState) endStatus() {
	s.busy = false
	s.clearStatus()
	s.status, s.detail = "", ""
	if s.stop != nil {
		close(s.stop)
		s.stop = nil
	}
}

// tick redraws the status line until stop closes, so the spinner and the time
// move through a step that reports nothing for a while.
func tick(stop chan struct{}) {
	t := time.NewTicker(100 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			mu.Lock()
			if q != nil && q.stop == stop {
				q.frame++
				q.clearStatus()
				q.drawStatus()
			}
			mu.Unlock()
		}
	}
}

var spinner = []rune("⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏")

func (s *quietState) clearStatus() {
	if s.tty && s.status != "" {
		_, _ = fmt.Fprint(s.out, "\r\033[K")
	}
}

func (s *quietState) drawStatus() {
	if s.tty && s.status != "" {
		_, _ = fmt.Fprint(s.out, s.line())
	}
}

// line is the status as drawn: never wider than the terminal, since a line that
// wraps cannot be cleared in place.
func (s *quietState) line() string {
	text := string(spinner[s.frame%len(spinner)]) + " " + s.status
	if s.detail != "" {
		text = strings.TrimSuffix(text, " …") + " · " + s.detail
	}
	if took := time.Since(s.started); took >= 2*time.Second {
		text += " (" + took.Round(time.Second).String() + ")"
	}
	width := s.width
	if width == 0 {
		width = terminalWidth(s.out)
	}
	if r := []rune(text); len(r) > width-1 {
		text = string(r[:width-2]) + "…"
	}
	return text
}

// Width is the width of the terminal out writes to, as terminalWidth reads it.
func Width(out io.Writer) int { return terminalWidth(out) }

// terminalWidth is the width of the terminal out writes to, from the terminal
// itself, else $COLUMNS, else 80.
func terminalWidth(out io.Writer) int {
	if f, ok := out.(*os.File); ok {
		if w := fileWidth(f); w > 0 {
			return w
		}
	}
	if w, err := strconv.Atoi(os.Getenv("COLUMNS")); err == nil && w > 0 {
		return w
	}
	return 80
}

// Say prints a line for the user above the status line. Otherwise (a run that is
// not quiet) it prints the line as it is.
func Say(format string, args ...any) {
	mu.Lock()
	defer mu.Unlock()
	if q == nil {
		_, _ = fmt.Fprintf(os.Stderr, format+"\n", args...)
		return
	}
	q.clearStatus()
	_, _ = fmt.Fprintf(q.out, format+"\n", args...)
	q.drawStatus()
}

// Failing is what a quiet run prints before its error: the status line goes, the
// warnings collected are printed, then the tail of the pipeline log, so the
// context of a failure is on screen without running it again. The caller prints
// the error after it, last on screen. It prints nothing in a run that is not
// quiet, whose log is already on screen.
func Failing() {
	mu.Lock()
	defer mu.Unlock()
	if q == nil {
		return
	}
	busy := q.busy
	q.endStatus()
	q.flushWarnings()
	tail := q.tail()
	if (!busy && !q.failed) || len(tail) == 0 {
		// A failure outside the pipeline (a usage error, a missing baseline) is
		// not explained by its log.
		return
	}
	_, _ = fmt.Fprintf(q.out, "\nLast %d lines of the pipeline log (all of it with --verbose):\n", len(tail))
	for _, l := range tail {
		_, _ = fmt.Fprintln(q.out, "  "+l)
	}
	_, _ = fmt.Fprintln(q.out)
}

// Fatalf ends the run with an error, after what Failing prints and before the
// note SetFatalNote names, if it has one to give. Otherwise it is log.Fatalf.
func Fatalf(format string, args ...any) {
	Failing()
	_ = log.Output(2, fmt.Sprintf(format, args...))
	mu.Lock()
	note := fatalNote
	mu.Unlock()
	if note != nil {
		if line := note(); line != "" {
			_, _ = fmt.Fprintf(os.Stderr, "\n%s\n", line)
		}
	}
	os.Exit(1)
}

var fatalNote func() string

// SetFatalNote names a line Fatalf prints after the error, when it returns one: the
// binary's update notice, which on a failure may be its cause.
func SetFatalNote(note func() string) {
	mu.Lock()
	defer mu.Unlock()
	fatalNote = note
}

func isTerminal(f *os.File) bool {
	if f == nil {
		return false
	}
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}
