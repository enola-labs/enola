package cppextractor

import (
	"bytes"
	"math/bits"
	"strings"

	"github.com/enola-labs/enola/internal/extractors/cfamily"
	"github.com/enola-labs/enola/internal/factpath"
	"github.com/enola-labs/enola/internal/facts"
)

// includeVisibility answers which directories a directory's files may see.
// Visibility follows includes file by file: a directory is in sight of another
// when one of its files includes, directly or through other headers, a header of
// that directory. What the rest of that directory includes is not, because no
// translation unit of the includer reads it.
type includeVisibility struct {
	ids   map[string]int32
	paths []string
	// edges maps a file to the files its includes name, as the path index places
	// them.
	edges [][]int32
	// maybe holds, for an include the index cannot place (a bare <name.h> found
	// through an -I path, an installed <pkg/name.h>, a path several headers end
	// with and no single root of the includer's tree holds), an edge to every file
	// it may name. What such a file sees is not known, so mayReach counts those
	// files as possibly in sight.
	maybe [][]int32
	// files lists each directory's files that include anything.
	files map[string][]int32
	// defined holds the functions defined in a source file with external linkage:
	// a caller needs a declaration of one, not the file that defines it.
	defined map[string]bool
	// unsure maps a file to the includes it makes that several files may answer,
	// as indexes into groups: the candidates of one include, under no single root
	// of the includer's tree (an architecture's <asm/byteorder.h>, which the build
	// configures). What every candidate includes is included whichever one it is.
	unsure  [][]int32
	groups  [][]int32
	certain map[int32][]int32
	// declaredIn holds, for a definition joined with a declaration in another
	// directory, the directories that declared it: a caller sees it through them.
	declaredIn map[string][]string
	// read reads a file, for the declarations a header makes.
	read     readFile
	declared map[int32]map[string]bool

	cache      map[string]map[string]bool
	maybeCache map[string]map[string]bool
	headers    map[string][]uint64
}

// buildIncludeVisibility records the file graph established by includes. It
// deliberately uses the same path index as resolveIncludeDependencies, so call
// resolution and the module graph cannot disagree about what an include names.
// The index's candidates are the possible targets of an include it does not place.
func buildIncludeVisibility(allFacts []facts.Fact, headerIndex *headerPathIndex, read readFile) *includeVisibility {
	v := &includeVisibility{ids: map[string]int32{}, files: map[string][]int32{}, defined: map[string]bool{},
		certain: map[int32][]int32{}, read: read, declared: map[int32]map[string]bool{},
		cache: map[string]map[string]bool{}, maybeCache: map[string]map[string]bool{}, headers: map[string][]uint64{}}
	groupOf := map[string]int32{}
	inHeader := map[string]bool{}
	listed := map[int32]bool{}
	seen := map[[2]int32]bool{}
	add := func(edges *[][]int32, from int32, to string) {
		t := v.id(to)
		if from == t || seen[[2]int32{from, t}] {
			return
		}
		seen[[2]int32{from, t}] = true
		for int(from) >= len(*edges) {
			*edges = append(*edges, nil)
		}
		(*edges)[from] = append((*edges)[from], t)
	}
	for i := range allFacts {
		f := &allFacts[i]
		if f.Kind == facts.KindSymbol && f.File != "" {
			if sk := f.PropString("symbol_kind"); sk == facts.SymbolFunc || sk == facts.SymbolMethod {
				if cfamily.IsHeader(f.File) {
					inHeader[f.Name] = true
				} else if _, internal := splitInternal(f.Name); !internal {
					v.defined[f.Name] = true
				}
			}
			continue
		}
		if f.Kind != facts.KindDependency || f.File == "" {
			continue
		}
		source := factpath.Dir(f.File)
		if source == "" {
			continue
		}
		from := v.id(f.File)
		if !listed[from] {
			listed[from] = true
			v.files[source] = append(v.files[source], from)
		}
		inc := f.PropString("include")
		if target := headerIndex.resolve(f.File, inc, f.PropString("include_style")); target != "" {
			add(&v.edges, from, target)
			continue
		}
		candidates, unsure := headerIndex.candidates(f.File, inc)
		for _, file := range candidates {
			add(&v.maybe, from, file)
		}
		if unsure && len(candidates) > 1 {
			key := strings.Join(candidates, "\x00")
			g, ok := groupOf[key]
			if !ok {
				g = int32(len(v.groups))
				groupOf[key] = g
				ids := make([]int32, len(candidates))
				for i, file := range candidates {
					ids[i] = v.id(file)
				}
				v.groups = append(v.groups, ids)
			}
			for int(from) >= len(v.unsure) {
				v.unsure = append(v.unsure, nil)
			}
			if !containsID(v.unsure[from], g) {
				v.unsure[from] = append(v.unsure[from], g)
			}
		}
	}
	for name := range inHeader {
		delete(v.defined, name)
	}
	return v
}

func (v *includeVisibility) id(path string) int32 {
	if id, ok := v.ids[path]; ok {
		return id
	}
	id := int32(len(v.paths))
	v.ids[path] = id
	v.paths = append(v.paths, path)
	return id
}

func containsID(ids []int32, id int32) bool {
	for _, x := range ids {
		if x == id {
			return true
		}
	}
	return false
}

// allows reports whether a fact in source may refer to targetName. A function
// defined with external linkage in a source file is declared by a header, and the
// prototype may sit in another directory than the definition: it is in sight when
// the caller's files and the definition's directory include a header in common
// that declares it.
func (v *includeVisibility) allows(source, targetName string) bool {
	dir, _, ok := cutFactDir(targetName)
	if !ok {
		return false
	}
	if v.seesDeclaration(source, targetName, false) {
		return true
	}
	return v.defined[targetName] && v.declaredInCommon(source, dir, lastScopeComponent(targetName))
}

// seesDeclaration reports whether source reaches the directory of the declaration
// named targetName, or one that declared it before it was joined with its
// definition (splitdecl.go). With may, an include the index cannot place counts
// (mayReach).
func (v *includeVisibility) seesDeclaration(source, targetName string, may bool) bool {
	dir, _, ok := cutFactDir(targetName)
	if !ok {
		return false
	}
	reach := v.reaches
	if may {
		reach = v.mayReach
	}
	if reach(source, dir) {
		return true
	}
	for _, declared := range v.declaredIn[targetName] {
		if reach(source, declared) {
			return true
		}
	}
	return false
}

// reaches reports whether target is source itself or the directory of a file the
// includes of source's files lead to, directly or transitively.
func (v *includeVisibility) reaches(source, target string) bool {
	if source == target {
		return true
	}
	reachable, _ := v.placed(source)
	return reachable[target]
}

// placed is what source's files reach over the placed includes: the directories,
// and the files as a set of ids.
func (v *includeVisibility) placed(source string) (map[string]bool, []uint64) {
	reachable, ok := v.cache[source]
	if !ok {
		var set []uint64
		reachable, set = v.closure(v.files[source], false)
		v.cache[source] = reachable
		v.headers[source] = set
	}
	return reachable, v.headers[source]
}

// mayReach is reaches with the includes the index could not place followed to
// every file they may name: false only when source cannot include target.
func (v *includeVisibility) mayReach(source, target string) bool {
	if source == target {
		return true
	}
	reachable, ok := v.maybeCache[source]
	if !ok {
		reachable, _ = v.closure(v.files[source], true)
		v.maybeCache[source] = reachable
	}
	return reachable[target]
}

// declaredInCommon reports whether a header the files of source and of dir both
// include declares name.
func (v *includeVisibility) declaredInCommon(source, dir, name string) bool {
	if v.read == nil {
		return false
	}
	_, x := v.placed(source)
	_, y := v.placed(dir)
	for w := range min(len(x), len(y)) {
		for word := x[w] & y[w]; word != 0; {
			b := bits.TrailingZeros64(word)
			word &^= 1 << uint(b)
			if v.declares(int32(w*64+b), name) {
				return true
			}
		}
	}
	return false
}

// declares reports whether the header with id declares name (declaredNames).
func (v *includeVisibility) declares(id int32, name string) bool {
	names, ok := v.declared[id]
	if !ok {
		names = map[string]bool{}
		if file := v.paths[id]; cfamily.IsHeader(file) {
			if src, err := v.read(file); err == nil {
				for _, n := range declaredNames(src) {
					names[n] = true
				}
			}
		}
		v.declared[id] = names
	}
	return names[name]
}

// declaredNames are the names src declares as functions, read from the text: an
// identifier before an opening parenthesis that follows a type (an identifier, a
// `*` or `&`), outside comments and preprocessor lines. A call follows an operator, a
// statement or a keyword (`return f(x)`), and a macro's name and body sit on its
// #define line, so neither counts.
func declaredNames(src []byte) []string {
	var out []string
	lineStart := true
	for i := 0; i < len(src); {
		c := src[i]
		if lineStart {
			j := i
			for j < len(src) && (src[j] == ' ' || src[j] == '\t') {
				j++
			}
			if j < len(src) && src[j] == '#' {
				// Skip the directive and its continuation lines.
				for j < len(src) && (src[j] != '\n' || src[j-1] == '\\') {
					j++
				}
				i = j
				continue
			}
		}
		lineStart = c == '\n'
		if c == '/' && i+1 < len(src) && (src[i+1] == '*' || src[i+1] == '/') {
			// A comment names functions in prose (`see foo()`).
			end := []byte("*/")
			if src[i+1] == '/' {
				end = []byte("\n")
			}
			if k := bytes.Index(src[i+2:], end); k >= 0 {
				i += 2 + k
			} else {
				i = len(src)
			}
			continue
		}
		if !isIdentStart(c) || i > 0 && isIdentPart(src[i-1]) {
			i++
			continue
		}
		start := i
		for i < len(src) && isIdentPart(src[i]) {
			i++
		}
		j := i
		for j < len(src) && (src[j] == ' ' || src[j] == '\t') {
			j++
		}
		if j < len(src) && src[j] == '(' && !keywords[string(src[start:i])] && followsType(src, start) {
			out = append(out, string(src[start:i]))
		}
	}
	return out
}

// followsType reports whether the identifier at start follows a type: an
// identifier other than a keyword that begins an expression, a `*` or a `&`,
// across block comments (`extern int /* __must_check */ ww_mutex_lock(`).
// (`} while (x)` and `int x = sizeof(y)` declare nothing.)
func followsType(src []byte, start int) bool {
	k := start - 1
	for k >= 0 {
		if src[k] == '/' && k > 0 && src[k-1] == '*' {
			open := bytes.LastIndex(src[:k-1], []byte("/*"))
			if open < 0 {
				return false
			}
			k = open - 1
			continue
		}
		if src[k] != ' ' && src[k] != '\t' && src[k] != '\n' && src[k] != '\r' && src[k] != '*' && src[k] != '&' {
			break
		}
		k--
	}
	if k < 0 || !isIdentPart(src[k]) {
		return false
	}
	end := k + 1
	for k >= 0 && isIdentPart(src[k]) {
		k--
	}
	return !keywords[string(src[k+1:end])]
}

// keywords are the C and C++ keywords that precede an expression or take a
// parenthesized operand: none is a function, nor a type a declaration follows.
var keywords = map[string]bool{
	"catch": true, "static_assert": true, "_Static_assert": true, "__attribute__": true,
	"alignas": true, "_Alignas": true, "noexcept": true, "requires": true, "defined": true,
	"return": true, "case": true, "else": true, "do": true, "sizeof": true, "typeof": true,
	"__typeof__": true, "alignof": true, "_Alignof": true, "goto": true, "if": true, "while": true,
	"for": true, "switch": true, "new": true, "delete": true, "throw": true, "co_return": true,
	"co_await": true, "co_yield": true, "and": true, "or": true, "not": true, "decltype": true,
}

// certainOf is what every candidate of group g includes, over the placed
// includes and what is certain of their own unsure includes.
func (v *includeVisibility) certainOf(g int32) []int32 {
	if c, ok := v.certain[g]; ok {
		return c
	}
	v.certain[g] = nil // a group reached again while it is computed adds nothing
	var common []uint64
	for i, c := range v.groups[g] {
		_, set := v.closure([]int32{c}, false)
		if i == 0 {
			common = set
			continue
		}
		for w := range common {
			common[w] &= set[w]
		}
	}
	var out []int32
	for w, word := range common {
		for word != 0 {
			b := bits.TrailingZeros64(word)
			word &^= 1 << uint(b)
			out = append(out, int32(w*64+b))
		}
	}
	v.certain[g] = out
	return out
}

// closure is the set of directories of the files roots reach by including, and
// the files themselves, over the placed includes and, with maybe, the unplaced
// ones too.
func (v *includeVisibility) closure(roots []int32, maybe bool) (map[string]bool, []uint64) {
	set := make([]uint64, (len(v.paths)+63)/64)
	has := func(id int32) bool { return set[id/64]&(1<<(uint(id)%64)) != 0 }
	mark := func(id int32) { set[id/64] |= 1 << (uint(id) % 64) }
	queue := append([]int32(nil), roots...)
	for _, r := range roots {
		mark(r)
	}
	reached := make([]uint64, len(set))
	visit := func(next int32) {
		if has(next) {
			return
		}
		mark(next)
		reached[next/64] |= 1 << (uint(next) % 64)
		queue = append(queue, next)
	}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if int(cur) < len(v.edges) {
			for _, next := range v.edges[cur] {
				visit(next)
			}
		}
		if maybe {
			if int(cur) < len(v.maybe) {
				for _, next := range v.maybe[cur] {
					visit(next)
				}
			}
			continue
		}
		if int(cur) < len(v.unsure) {
			for _, g := range v.unsure[cur] {
				for _, next := range v.certainOf(g) {
					visit(next)
				}
			}
		}
	}
	dirs := map[string]bool{}
	for w, word := range reached {
		for word != 0 {
			b := bits.TrailingZeros64(word)
			word &^= 1 << uint(b)
			dirs[factpath.Dir(v.paths[w*64+b])] = true
		}
	}
	return dirs, reached
}
