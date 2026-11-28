package cppextractor

import (
	"bytes"
	"path"
	"regexp"
	"strings"

	"github.com/enola-labs/enola/internal/extractors/cfamily"
	"github.com/enola-labs/enola/internal/factpath"
)

// A shader's header is often a .h, and C and Objective-C sources include headers of
// the same name ending beside it. Which language one is in is read from the includes:
// one the host includes is a C header, and when shaders include it too the Metal pass
// reads it as well, so that a shader's call into it resolves. One only shaders reach,
// or that brings in Metal's library for every reader, is Metal.

// metalHeaderSet sorts the headers shaders reach.
type metalHeaderSet struct {
	own    map[string]bool // Metal: no C reader
	shared map[string]bool // read by the host too
	inc    *includeGraph
}

// readFile reads one repo-relative file.
type readFile func(relFile string) ([]byte, error)

var (
	includeLine      = regexp.MustCompile(`(?m)^[ \t]*#[ \t]*(?:include|import)[ \t]*(?:"([^"\n]+)"|<([^>\n]+)>)`)
	metalOnly        = regexp.MustCompile(`\[\[\s*(?:kernel|stitchable|stage_in|thread_position_in_\w+|(?:buffer|texture|threadgroup)\s*\()`)
	metalLibraryLine = regexp.MustCompile(`^[ \t]*(?:#[ \t]*include[ \t]*<metal_\w+>|using[ \t]+namespace[ \t]+metal[ \t]*;)`)
	conditionalLine  = regexp.MustCompile(`^[ \t]*#[ \t]*(if|ifdef|ifndef|endif)\b(.*)`)
)

// isHostSource reports a source outside Metal that includes C headers.
func isHostSource(f string) bool {
	switch strings.ToLower(path.Ext(f)) {
	case ".m", ".mm":
		return true
	}
	return cfamily.IsC(f) || cfamily.IsCpp(f) || strings.HasSuffix(strings.ToLower(f), "bridging-header.h")
}

// classifyMetalHeaders sorts the headers among files. Nothing is read in a repository
// without shaders.
func classifyMetalHeaders(files []string, read readFile) metalHeaderSet {
	set := metalHeaderSet{own: map[string]bool{}, shared: map[string]bool{}}
	var shaders, hosts []string
	for _, f := range files {
		switch {
		case cfamily.IsMetal(f):
			shaders = append(shaders, f)
		case isHostSource(f):
			hosts = append(hosts, f)
		}
	}
	if len(shaders) == 0 {
		return set
	}
	inc := newIncludeGraph(files, read)
	set.inc = inc
	byHost := inc.closure(hosts)
	roots := shaders
	for _, f := range files {
		// A library compiled from strings has kernel headers no shader includes.
		if cfamily.IsHeader(f) && !byHost[f] && isMetalSource(inc.source(f)) {
			set.own[f] = true
			roots = append(roots, f)
		}
	}
	for f := range inc.closure(roots) {
		switch {
		case !cfamily.IsHeader(f):
		case byHost[f]:
			set.shared[f] = true
		default:
			set.own[f] = true
		}
	}
	return set
}

// isMetalSource reports a source only Metal compiles: one with its attributes, or that
// brings in its library for every reader.
func isMetalSource(src []byte) bool {
	return metalOnly.Match(src) || bringsMetalLibrary(src)
}

// bringsMetalLibrary reports whether a header includes a <metal_...> header, or uses
// its namespace, outside a conditional on the compiler being Metal's, so that only Metal can compile it.
func bringsMetalLibrary(src []byte) bool {
	if !bytes.Contains(src, []byte("<metal_")) && !bytes.Contains(src, []byte("namespace")) {
		return false
	}
	var guards []bool
	guarded := func() bool {
		for _, g := range guards {
			if g {
				return true
			}
		}
		return false
	}
	for line := range bytes.Lines(src) {
		if m := conditionalLine.FindSubmatch(line); m != nil {
			if string(m[1]) != "endif" {
				guards = append(guards, bytes.Contains(m[2], []byte("__METAL")))
			} else if len(guards) > 0 {
				guards = guards[:len(guards)-1]
			}
			continue
		}
		if metalLibraryLine.Match(line) && !guarded() {
			return true
		}
	}
	return false
}

// includeGraph resolves and follows quoted and path-qualified includes.
type includeGraph struct {
	read     readFile
	sources  map[string][]byte
	files    map[string]bool
	bySuffix map[string]string // a unique path suffix -> file, "" when several share it
}

func newIncludeGraph(files []string, read readFile) *includeGraph {
	g := &includeGraph{read: read, sources: map[string][]byte{}, files: map[string]bool{}, bySuffix: map[string]string{}}
	for _, f := range files {
		if !cfamily.IsHeader(f) && !cfamily.IsMetal(f) {
			continue
		}
		g.files[f] = true
		for suffix := f; ; {
			if other, taken := g.bySuffix[suffix]; taken && other != f {
				g.bySuffix[suffix] = ""
			} else {
				g.bySuffix[suffix] = f
			}
			_, rest, ok := strings.Cut(suffix, "/")
			if !ok {
				break
			}
			suffix = rest
		}
	}
	return g
}

func (g *includeGraph) source(f string) []byte {
	src, ok := g.sources[f]
	if !ok {
		src, _ = g.read(f)
		g.sources[f] = src
	}
	return src
}

// closure is every file the roots reach by including.
func (g *includeGraph) closure(roots []string) map[string]bool {
	seen := map[string]bool{}
	stack := append([]string(nil), roots...)
	for len(stack) > 0 {
		f := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		for _, m := range includeLine.FindAllSubmatch(g.source(f), -1) {
			to := g.resolve(f, string(m[1]), string(m[2]))
			if to != "" && !seen[to] {
				seen[to] = true
				stack = append(stack, to)
			}
		}
	}
	return seen
}

// resolve is the file an include names: beside the includer, or the one file of that
// path suffix. A bare <name> is the toolchain's.
func (g *includeGraph) resolve(from, quoted, angled string) string {
	name := quoted
	if name == "" {
		if !strings.Contains(angled, "/") {
			return ""
		}
		name = angled
	}
	if rel := path.Join(factpath.Dir(from), name); g.files[rel] {
		return rel
	}
	return g.bySuffix[path.Clean(name)]
}
