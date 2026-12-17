package engine

import (
	"fmt"
	"path/filepath"
	"runtime/debug"
	"strings"
)

// recoverPlugin runs one plugin call and turns a panic in it into an error naming the
// plugin and the frame that panicked. Extractors parse arbitrary source, so a bug
// on one input is a matter of time; unguarded, it costs the whole run, and in an
// MCP server the process: extraction runs on the cluster prefetch goroutines and
// explainers on the analysis workers, which no tool handler's recover reaches.
// Guarded, it costs that plugin's output, and the caller records it the way it
// records the plugin's own errors.
func recoverPlugin(kind, name string, fn func() error) (err error) {
	defer func() {
		if v := recover(); v != nil {
			err = fmt.Errorf("%s %s panicked: %v%s", kind, name, v, panicFrame(debug.Stack()))
		}
	}()
	return fn()
}

// panicFrame names the first non-runtime frame below panic() in a stack from
// debug.Stack, as " in pkg.Func (file.go:12)", or "" when none can be read.
func panicFrame(stack []byte) string {
	lines := strings.Split(string(stack), "\n")
	i := 0
	for ; i < len(lines); i++ {
		if strings.HasPrefix(lines[i], "panic(") {
			break
		}
	}
	for i += 2; i+1 < len(lines); i += 2 {
		fn := lines[i]
		if strings.HasPrefix(fn, "runtime.") {
			continue
		}
		if p := strings.LastIndex(fn, "("); p > 0 {
			fn = fn[:p]
		}
		fn = fn[strings.LastIndex(fn, "/")+1:]
		loc := strings.TrimSpace(lines[i+1])
		if sp := strings.IndexByte(loc, ' '); sp > 0 {
			loc = loc[:sp]
		}
		return fmt.Sprintf(" in %s (%s)", fn, filepath.Base(loc))
	}
	return ""
}
