// Package command implements the subcommands every enola binary shares — the gate
// (`check`, `baseline`), the reports (`coverage`, `doctor`), the installer
// (`install`/`uninstall`) and the session hooks (`hook`).
//
// They are built on enola's internal packages — the engine's baseline resolution, the
// hook heartbeat, the file lock — and gathering them behind one surface keeps the gate's
// exit-code contract and the hook's silence rules in a single place rather than restated
// at every call site.
//
// Deliberately not folded into pkg/cli: that package is pure text (help and the tool
// catalogue) and anything wanting only `--help` would otherwise pull in the whole engine.
// This package imports pkg/cli, not the other way round.
package command

import (
	"context"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/enola-labs/enola/internal/clilog"
	"github.com/enola-labs/enola/internal/config"
	"github.com/enola-labs/enola/internal/engine"
	"github.com/enola-labs/enola/internal/updatecheck"
	"github.com/enola-labs/enola/internal/version"
	"github.com/enola-labs/enola/pkg/bootstrap"
	"github.com/enola-labs/enola/pkg/cli"
)

// Runner runs the shared subcommands on behalf of one binary.
//
// The binary is held rather than passed per call because it reaches almost every
// user-facing string: usage blocks, error prefixes, and — the part that matters — the
// commands suggested in remedies. A gate that tells the user to run
// `enola baseline pin` names a binary they may not have installed.
type Runner struct {
	bin cli.Binary
	// own are subcommands the BINARY dispatches for itself, before delegating here.
	// They are not run by this package, but they are still part of what the binary
	// accepts, so they belong in the typo suggestions and the "expected one of" list —
	// otherwise `enola upgrad` is told upgrade is not a command of any kind.
	own []string
	// helpOnly is set when this run only prints a command's help, which ends
	// without the update notice.
	helpOnly bool
}

// newEngine builds an engine for a shared command. Every command that needs one must go
// through here rather than calling bootstrap.NewEngine directly, so there is a single
// place to configure what these commands construct.
func (r *Runner) newEngine(opts bootstrap.Options) (*bootstrap.Engine, *config.Config, error) {
	return bootstrap.NewEngine(opts)
}

// New returns a Runner for the given binary. ownSubcommands names commands the binary
// handles itself (cmd/enola passes "upgrade"); they are recognised for diagnostics but
// never dispatched here.
func New(bin cli.Binary, ownSubcommands ...string) *Runner {
	return &Runner{bin: bin, own: ownSubcommands}
}

// knownSubcommands is everything the binary accepts: what this package dispatches,
// whatever the binary dispatches for itself, and `help`, which HelpArgs rewrites away
// before either sees it.
func (r *Runner) knownSubcommands() []string {
	return append(append(append([]string{}, Subcommands()...), r.own...), "help")
}

// name is the binary as a user types it, used in usage lines and suggested commands.
func (r *Runner) name() string {
	if r.bin.Name == "" {
		return "enola"
	}
	return r.bin.Name
}

// buildVersion is the version of the binary running these commands — its own, not
// enola's. See cli.Binary.Version for why the two differ in a wrapper.
func (r *Runner) buildVersion() string {
	if r.bin.Version == "" {
		return version.Version
	}
	return r.bin.Version
}

// selfUpgrades reports whether this binary can replace itself in place, which is the
// same question as whether it dispatches `upgrade`: cmd/enola passes it to New as its
// own subcommand, and a wrapper — shipping through its own release path — does not.
//
// It gates the update notice as well as the suggested command, because the two are one
// decision. The notice compares against ENOLA's release manifest, so in a wrapper it
// would not merely name a command that does not exist: it would compare a version from
// a different release stream against enola's and advertise the difference as an
// upgrade. Silence is the only correct output there.
//
// Today the notice is suppressed in the wrapper by accident — updatecheck.Suppressed
// reads internal/version, which no wrapper stamps, so it is permanently "dev". This
// makes the intent explicit rather than a consequence of an unstamped variable, which
// is the sort of thing that stops being true the moment somebody adds a -X flag.
func (r *Runner) selfUpgrades() bool { return slices.Contains(r.own, "upgrade") }

// updateNotice writes the "a newer enola is available" line, when there is one to write
// and this binary is the one it is about. See selfUpgrades.
func (r *Runner) updateNotice(w io.Writer) {
	if !r.selfUpgrades() {
		return
	}
	updatecheck.Fprint(w, engine.ExtractorVersion())
}

// exit ends a command that ran, with the update notice last on screen: a command
// that answered is the moment someone at a shell can act on it. doctor reports the
// update in its own output, and the server, the dashboard and the hooks never end
// this way.
func (r *Runner) exit(code int) {
	if !r.helpOnly { // a help page is about the command, not the build
		r.updateNotice(os.Stderr)
	}
	osExit(code)
}

// osExit is os.Exit, indirected so a test can see a command end without ending.
var osExit = os.Exit

// Subcommands are the commands Dispatch handles. Exported so a binary's --help can be
// checked against what it can actually run: the shared help documents all of these, and
// a binary that advertises one it does not dispatch sends the caller into whatever its
// argument parser does with an unrecognised word.
//
// `upgrade` is deliberately absent. It is dispatched by cmd/enola itself, which ships
// release path — so cmd/enola dispatches it itself, before calling Dispatch.
func Subcommands() []string {
	return []string{"check", "cluster", "constraints", "plan", "coverage", "endpoint", "impact", "locate", "tests", "touched", "flows", "doctor", "providers", "dashboard", "baseline", "log", "show", "diff", "blame", "gc", "history", "install", "uninstall", "hook", "serve"}
}

// Dispatch runs the subcommand named by args[0], if it is one of Subcommands().
//
// It reports whether it handled the arguments. In practice a handled command exits the
// process — the gate exits with its verdict's code, the hook always exits 0 — so the
// false return is the load-bearing one: it tells the caller this was not a subcommand
// and its own flag parsing should continue.
//
// args is the argument list WITHOUT the program name (os.Args[1:]).
func (r *Runner) Dispatch(ctx context.Context, args []string) bool {
	if len(args) == 0 {
		return false
	}

	// Refresh the update cache from here, because this is the one place every shared
	// subcommand passes through: putting it in each command instead would make the notice
	// depend on which command someone happens to run, which is how it came to depend on
	// having agent hooks installed in the first place.
	//
	// Excluding `hook`: it refreshes inside the detached child it already starts, and its
	// contract is to add nothing to session-start latency — not even one spawn. Excluding
	// unrecognised arguments too, so a typo does not start a process before being told it
	// was a typo.
	if args[0] != "hook" && slices.Contains(Subcommands(), args[0]) {
		SpawnUpdateRefresh()
	}

	if slices.Contains(Subcommands(), args[0]) && HelpRequested(args[1:]) {
		args = helpPath(args)
		r.helpOnly = true
	}

	// A command shows its answer, not every step of the snapshot it answers from;
	// --verbose shows those. Not the server and the dashboard, whose stderr is their
	// log, nor hook, which discards it, nor the commands whose whole output is
	// about the machine (install, doctor, providers).
	if slices.Contains(Subcommands(), args[0]) && !slices.Contains(loggingCommands, args[0]) {
		clilog.Quiet(os.Stderr)
	}

	switch args[0] {
	case "check":
		r.Check(ctx, args[1:]) // exits with the verdict's code
	case "cluster":
		r.Cluster(args[1:])
		r.exit(0)
	case "constraints":
		// lint exits with its own verdict (0 valid, 1 problems, 2 could not run) and
		// mine exits 0 itself, but init and explain RETURN on success — and a handler
		// that returns lands back in main's flag loop, which hands "constraints" to
		// UnknownArgHelp and prints `unknown command "constraints" — did you mean
		// "constraints"?` before exiting 1. A successful init reported itself as a
		// failure for as long as the command had existed, so a caller scripting it
		// had to read what it wrote and ignore the code it exited with.
		r.Constraints(args[1:])
		r.exit(0)
	case "plan":
		r.Plan(ctx, args[1:])
		r.exit(0)
	case "coverage":
		r.Coverage(ctx, args[1:])
		r.exit(0)
	case "endpoint":
		r.Endpoint(ctx, args[1:])
		r.exit(0)
	case "impact":
		r.Impact(ctx, args[1:]) // exits with its own code
	case "locate":
		r.Locate(ctx, args[1:]) // exits with its own code
	case "tests":
		r.Tests(ctx, args[1:]) // exits with its own code
	case "touched":
		r.Touched(ctx, args[1:]) // exits with its own code
	case "flows":
		r.Flows(ctx, args[1:]) // exits with its own code
	case "doctor":
		r.Doctor(args[1:])
		os.Exit(0)
	case "providers":
		r.Providers(ctx, args[1:])
		r.exit(0)
	case "dashboard":
		r.Dashboard(ctx, args[1:])
		os.Exit(0)
	case "baseline":
		r.Baseline(args[1:])
		r.exit(0)
	case "log":
		r.Log(args[1:])
		r.exit(0)
	case "show":
		r.Show(args[1:])
		r.exit(0)
	case "diff":
		r.Diff(args[1:])
		r.exit(0)
	case "blame":
		r.Blame(args[1:])
		r.exit(0)
	case "gc":
		r.GC(args[1:])
		r.exit(0)
	case "history":
		r.History(args[1:])
		r.exit(0)
	case "hook":
		r.Hook(ctx, args[1:]) // always exits 0; never disturbs a session
	case "serve":
		r.Serve(ctx, args[1:]) // exits with its own code
	case "install":
		r.Install(args[1:], false)
		r.exit(0)
	case "uninstall":
		r.Install(args[1:], true)
		r.exit(0)
	default:
		return false
	}
	return true
}

// loggingCommands keep the full log without --verbose.
var loggingCommands = []string{"hook", "serve", "dashboard", "install", "uninstall", "doctor", "providers"}

// UnknownArgHelp explains a rejected argument in terms of what the caller probably meant.
//
// The two cases worth separating are a mistyped subcommand and a bad path: telling
// someone who typed `enola chekc .` that "no such file or directory" would send them
// looking at their filesystem rather than at their spelling.
func (r *Runner) UnknownArgHelp(arg string) string {
	if !strings.HasPrefix(arg, "-") && !strings.ContainsAny(arg, "/\\.") {
		if near := r.closestSubcommand(arg); near != "" {
			if near == "help" {
				return fmt.Sprintf("unknown command %q — did you mean %q?\n\n    %s help\n    %s help <command>",
					arg, near, r.name(), r.name())
			}
			return fmt.Sprintf("unknown command %q — did you mean %q?\n\n    %s %s --help\n\nRun `%s --help` for all commands.",
				arg, near, r.name(), near, r.name())
		}
		return fmt.Sprintf("unknown command %q (expected one of: %s), and it is not a path either.\n\nRun `%s --help`.",
			arg, strings.Join(r.knownSubcommands(), ", "), r.name())
	}
	if strings.HasPrefix(arg, "-") {
		return fmt.Sprintf("unknown flag %q — run `%s --help` for the supported flags.", arg, r.name())
	}
	return notAPathHelp(arg)
}

// notAPathHelp explains a path argument that names nothing on disk. The top level and
// every subcommand's positional share it, so both reject a mistyped path in the same words.
func notAPathHelp(arg string) string {
	return fmt.Sprintf("%q is neither a directory (a repository) nor an existing file (a config).\n\n"+
		"A path naming a DIRECTORY is treated as a repository; one naming a FILE is treated as a config.", arg)
}

// closestSubcommand returns the known subcommand within edit distance 2 of arg, if any —
// enough to catch a transposition or a doubled letter without guessing wildly.
func (r *Runner) closestSubcommand(arg string) string {
	best, bestDist := "", 3
	for _, cmd := range r.knownSubcommands() {
		if d := editDistance(strings.ToLower(arg), cmd); d < bestDist {
			best, bestDist = cmd, d
		}
	}
	return best
}

// editDistance is the standard Levenshtein distance over two short ASCII words.
func editDistance(a, b string) int {
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, min(cur[j-1]+1, prev[j-1]+cost))
		}
		prev, cur = cur, prev
	}
	return prev[len(b)]
}

// HelpRequested reports whether args ask for help: -h, -help or --help anywhere before a
// bare "--". It exists for the commands whose arguments the flag package never sees as
// flags, because a word comes first: `baseline pin --help` stops parsing at "pin", and the
// --help after it arrived as a path. Those commands ran instead of describing themselves,
// and for `baseline pin` and `upgrade` running is not harmless.
func HelpRequested(args []string) bool {
	for _, a := range args {
		switch a {
		case "--":
			return false
		case "-h", "-help", "--help":
			return true
		}
	}
	return false
}

// IsDirectory reports whether path names an existing directory. Used throughout to tell
// a repository argument from a config-file argument — the distinction that makes
// `--explain /path/to/repo` and `--explain cluster.yaml` both unambiguous.
func IsDirectory(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.IsDir()
}

// FileExists reports whether path names an existing non-directory file.
func FileExists(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && !fi.IsDir()
}

// isDirectory / fileExists are the unexported spellings the moved command files use.
func isDirectory(path string) bool { return IsDirectory(path) }
func fileExists(path string) bool  { return FileExists(path) }
