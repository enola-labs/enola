package cppextractor

import (
	"bytes"
	"math/bits"
	"regexp"
	"slices"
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
	// certainDirs holds, for a group, the directories every candidate reaches:
	// the copies of <linux/byteorder/little_endian.h> and big_endian.h that two
	// architectures' <asm/byteorder.h> include are two files of one directory,
	// which declares the same functions in each.
	certainDirs map[int32][]string
	// read reads a file, for the declarations a header makes.
	read     readFile
	declared map[int32]map[string]bool

	// includers maps a file to the files that include it (placed includes, and
	// each candidate of an include the build configures).
	includers [][]int32
	ctxCache  map[string]map[string]bool
	// file is the file whose facts are being resolved (at).
	file string
	// units caches unitDirs.
	units map[string][]string
	// byDir lists each directory's files.
	byDir map[string][]int32
	// unplaced holds the files that include a header no file in the tree has
	// (a generated vmlinux.h): a function defined in the tree may be declared
	// there, so a call in such a file may bind to its one definition. Not a file
	// that includes the C library's or the platform's headers (a program's
	// <stdio.h>, <windows.h>, <vector>): a call it does not declare may be theirs
	// (sched_setaffinity, CloseHandle). Nor a name the tree defines as a macro
	// (list_for_each_entry, BIT): that call is the macro's expansion. Only a free
	// function: a generated header declares C functions (vmlinux.h's kfuncs), and a
	// member bound by its short name would be any class's.
	unplaced map[string]bool
	// isMacro reports whether the tree defines a name as a macro.
	isMacro func(string) bool
	// externs caches externHere's names per file, called calledHere's.
	externs, called map[string]map[string]bool
	// lone lists, per directory, the headers its files include by a bare name the
	// index does not place (no build file puts them on the include path) and the
	// tree holds once: a test's <glib.h> is the project's own eglib/glib.h. The
	// module graph and type lookup keep it unplaced; a function call follows it
	// (allows).
	lone map[string][]int32

	cache      map[string]map[string]bool
	maybeCache map[string]map[string]bool
	// altCache caches alternativesReach per source directory, families
	// familyOf per group.
	altCache map[string][]uint64
	families map[int32]map[int32]string
	largest  map[int32]string
	// fileDir, dirIDs and dirName intern the directories of files (dirOf),
	// besides caches besideDir.
	fileDir []int32
	dirIDs  map[string]int32
	dirName []string
	besides map[besideKey]bool
	// owns caches ownCandidate.
	owns map[ownKey]int32
	// grouped holds the files that are one of a group's candidates.
	grouped map[int32]bool
	headers map[string][]uint64
}

// buildIncludeVisibility records the file graph established by includes. It
// deliberately uses the same path index as resolveIncludeDependencies, so call
// resolution and the module graph cannot disagree about what an include names.
// The index's candidates are the possible targets of an include it does not place.
func buildIncludeVisibility(allFacts []facts.Fact, headerIndex *headerPathIndex, read readFile) *includeVisibility {
	v := &includeVisibility{ids: map[string]int32{}, files: map[string][]int32{}, defined: map[string]bool{},
		certain: map[int32][]int32{}, certainDirs: map[int32][]string{}, read: read, declared: map[int32]map[string]bool{},
		ctxCache: map[string]map[string]bool{}, lone: map[string][]int32{}, unplaced: map[string]bool{}, units: map[string][]string{}, cache: map[string]map[string]bool{}, maybeCache: map[string]map[string]bool{}, headers: map[string][]uint64{}}
	groupOf := map[string]int32{}
	inHeader := map[string]bool{}
	hosted := map[string]bool{} // files that include the C library's or the platform's headers
	listed := map[int32]bool{}
	seen := map[[2]int32]bool{}
	add := func(edges *[][]int32, from int32, to string) bool {
		t := v.id(to)
		if from == t || seen[[2]int32{from, t}] {
			return false
		}
		seen[[2]int32{from, t}] = true
		for int(from) >= len(*edges) {
			*edges = append(*edges, nil)
		}
		(*edges)[from] = append((*edges)[from], t)
		return true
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
		includedBy := func(target string) {
			t := v.id(target)
			for int(t) >= len(v.includers) {
				v.includers = append(v.includers, nil)
			}
			v.includers[t] = append(v.includers[t], from)
		}
		if !listed[from] {
			listed[from] = true
			v.files[source] = append(v.files[source], from)
		}
		inc := f.PropString("include")
		if isHostedHeader(inc) {
			hosted[f.File] = true
		}
		if target := headerIndex.resolve(f.File, inc, f.PropString("include_style")); target != "" {
			if add(&v.edges, from, target) {
				includedBy(target)
			}
			continue
		}
		candidates, unsure := headerIndex.candidates(f.File, inc)
		// A header no file in the tree has, or only another tree has, and not the
		// toolchain's, is one the build generates (vmlinux.h): what it declares is
		// not known.
		if (len(candidates) == 0 || headerIndex.elsewhere(f.File, inc, candidates)) && !isSystemHeader(inc) {
			v.unplaced[f.File] = true
		}
		if len(candidates) == 1 && !unsure && !strings.ContainsRune(inc, '/') {
			if id := v.id(candidates[0]); !containsID(v.lone[source], id) {
				v.lone[source] = append(v.lone[source], id)
			}
		}
		for _, file := range candidates {
			// One of several candidates the build configures is included: each
			// counts the includer as one, for what it relies on (context).
			if add(&v.maybe, from, file) && unsure && len(candidates) > 1 {
				includedBy(file)
			}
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
	// A program reaches the C library's headers through its own (a config.h
	// that includes <pthread.h>) as often as directly.
	for file := range v.unplaced {
		if hosted[file] {
			delete(v.unplaced, file)
			continue
		}
		_, reached := v.closure([]int32{v.ids[file]}, false, file)
		for w, word := range reached {
			for ; word != 0; word &= word - 1 {
				if hosted[v.paths[w*64+bits.TrailingZeros64(word)]] {
					delete(v.unplaced, file)
					break
				}
			}
			if !v.unplaced[file] {
				break
			}
		}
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
	dir, scoped, ok := cutFactDir(targetName)
	if !ok {
		return false
	}
	if v.seesDeclaration(source, targetName, false) {
		return true
	}
	for _, id := range v.lone[source] {
		if factpath.Dir(v.paths[id]) == dir {
			return true // what the one header of that name defines or declares
		}
	}
	if !v.defined[targetName] {
		return false
	}
	name := lastScopeComponent(targetName)
	return v.declaredInCommon(source, dir, name) || v.includedBy(dir) || v.externHere(name) ||
		v.unplaced[v.file] && !strings.Contains(scoped, "::") && (v.isMacro == nil || !v.isMacro(name)) && v.calledHere(name)
}

// externHere reports whether the file at names declares name extern itself
// (`extern bool PalGenerateCoreDump(...);` in the function that calls it), or
// looks it up by name through a macro of its own that makes a string of its
// argument (`SYM_LOOKUP (mono_class_from_name)` for a dlsym): either way it names
// the definition another file has, with no header.
func (v *includeVisibility) externHere(name string) bool {
	if v.file == "" || v.read == nil {
		return false
	}
	names, ok := v.externs[v.file]
	if !ok {
		names = map[string]bool{}
		src, err := v.read(v.file)
		extern := err == nil && bytes.Contains(src, []byte("extern"))
		stringizing := err == nil && bytes.Contains(src, []byte("#define")) && mayStringize(src)
		if extern || stringizing {
			text := lineComment.ReplaceAll(blockComment.ReplaceAll(src, nil), nil)
			if extern {
				for _, m := range externDecl.FindAllSubmatch(text, -1) {
					names[string(m[1])] = true
				}
			}
			if stringizing {
				lookedUpByName(text, names)
			}
		}
		if v.externs == nil {
			v.externs = map[string]map[string]bool{}
		}
		v.externs[v.file] = names
	}
	return names[name]
}

// calledHere reports whether the file at names calls name, written name( in it:
// a name it passes as a value (a BPF map, a macro's argument) is not one a
// generated header declares.
func (v *includeVisibility) calledHere(name string) bool {
	if v.file == "" || v.read == nil {
		return false
	}
	names, ok := v.called[v.file]
	if !ok {
		names = map[string]bool{}
		if src, err := v.read(v.file); err == nil {
			callSites(lineComment.ReplaceAll(blockComment.ReplaceAll(src, nil), nil), names)
		}
		if v.called == nil {
			v.called = map[string]map[string]bool{}
		}
		v.called[v.file] = names
	}
	return names[name]
}

// callSite is a name followed by an argument list: `name (`.
// callSites adds to names each identifier text calls: one followed by an
// opening parenthesis, spaces between.
func callSites(text []byte, names map[string]bool) {
	for i := 0; i < len(text); {
		if !isIdentByte(text[i]) {
			i++
			continue
		}
		start := i
		for i < len(text) && isIdentByte(text[i]) {
			i++
		}
		if c := text[start]; c >= '0' && c <= '9' {
			continue // a number, or an identifier's tail
		}
		j := i
		for j < len(text) && (text[j] == ' ' || text[j] == '\t' || text[j] == '\n' || text[j] == '\r' || text[j] == '\f') {
			j++
		}
		if j < len(text) && text[j] == '(' {
			names[string(text[start:i])] = true
		}
	}
}

// mayStringize reports whether src has a '#' after an opening parenthesis or a
// comma, spaces and tabs between, or after a comment's end: without one no macro
// in it passes a parameter as a string (stringizes), with comments stripped or not.
func mayStringize(src []byte) bool {
	for i := bytes.IndexByte(src, '#'); i >= 0; {
		j := i - 1
		for j >= 0 && (src[j] == ' ' || src[j] == '\t') {
			j--
		}
		if j >= 0 && (src[j] == '(' || src[j] == ',' || src[j] == '/') {
			return true
		}
		next := bytes.IndexByte(src[i+1:], '#')
		if next < 0 {
			break
		}
		i += 1 + next
	}
	return false
}

// externDecl is an extern function declaration: `extern bool name(`.
var externDecl = regexp.MustCompile(`\bextern\s+(?:"C"\s+)?[\w\s*]+?[\s*](\w+)\s*\(`)

// macroDefine is a function-like #define with its parameters and its body, the
// continued lines included.
var macroDefine = regexp.MustCompile(`(?m)^[ \t]*#[ \t]*define[ \t]+(\w+)\(([\w\s,]*)\)((?:[^\n]*\\\n)*[^\n]*)`)

// lookedUpByName adds to names the identifiers text passes to a macro it defines
// that makes a string of that parameter (`#name`, not `##name`): a symbol the code
// looks up by name.
func lookedUpByName(text []byte, names map[string]bool) {
	for _, m := range macroDefine.FindAllSubmatch(text, -1) {
		var stringized []int
		for i, param := range strings.Split(string(m[2]), ",") {
			param = strings.TrimSpace(param)
			if param == "" {
				continue
			}
			if stringizes(m[3], param) {
				stringized = append(stringized, i)
			}
		}
		if len(stringized) == 0 {
			continue
		}
		use := regexp.MustCompile(`\b` + regexp.QuoteMeta(string(m[1])) + `\s*\(([\w\s,]*)\)`)
		for _, call := range use.FindAllSubmatch(text, -1) {
			args := strings.Split(string(call[1]), ",")
			for _, i := range stringized {
				if i < len(args) {
					if arg := strings.TrimSpace(args[i]); identifier.MatchString(arg) {
						names[arg] = true
					}
				}
			}
		}
	}
}

// stringizes reports whether a macro body makes a string of param (#param), as
// an argument of its own, and uses it for nothing but that and token pasting
// (sym_##param): a body that also takes the argument as a value
// (register_icall's (gconstpointer)func) is compiled against the declaration in
// sight, as any other use, and a string glued to other text is no name.
func stringizes(body []byte, param string) bool {
	found := false
	for i := 0; i+len(param) <= len(body); i++ {
		if !bytes.HasPrefix(body[i:], []byte(param)) || (i > 0 && isIdentByte(body[i-1])) ||
			(i+len(param) < len(body) && isIdentByte(body[i+len(param)])) {
			continue
		}
		before := bytes.TrimRight(body[:i], " \t")
		after := bytes.TrimLeft(body[i+len(param):], " \t")
		switch {
		case bytes.HasSuffix(before, []byte("##")) || bytes.HasPrefix(after, []byte("##")):
		case bytes.HasSuffix(before, []byte("#")):
			// The string is an argument of its own (lookup (#name)), not glued
			// to other text (an instruction in " " #op " ,%0").
			lead := bytes.TrimRight(before[:len(before)-1], " \t")
			if !bytes.HasSuffix(lead, []byte("(")) && !bytes.HasSuffix(lead, []byte(",")) ||
				!bytes.HasPrefix(after, []byte(")")) && !bytes.HasPrefix(after, []byte(",")) {
				return false
			}
			found = true
		default:
			return false
		}
		i += len(param) - 1
	}
	return found
}

var identifier = regexp.MustCompile(`^[A-Za-z_]\w*$`)

func isIdentByte(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// includedBy reports whether the files of dir include the file at names: a
// header whose inline code names a function the including program defines
// (btree-type.h's `visitorl`, declared under a macro-made name) is read by the
// file defining it.
func (v *includeVisibility) includedBy(dir string) bool {
	if v.file == "" || !cfamily.IsHeader(v.file) {
		return false
	}
	id, ok := v.ids[v.file]
	if !ok {
		return false
	}
	_, y := v.placed(dir)
	return int(id/64) < len(y) && y[id/64]&(1<<(uint(id)%64)) != 0
}

// alternative reports whether the file at id is one of the candidates of an
// include the build configures (lib/crypto/arm64/aes.h for lib/crypto's
// <aes.h>).
func (v *includeVisibility) alternative(id int32) bool {
	if v.grouped == nil {
		v.grouped = map[int32]bool{}
		for _, group := range v.groups {
			for _, c := range group {
				v.grouped[c] = true
			}
		}
	}
	return v.grouped[id]
}

// includersReach reports whether a directory whose files include the header at
// file, other than target itself, reaches target, when the header is one of the
// alternatives an include the build configures names: an architecture's
// lib/crypto/arm64/aes.h defines what include/crypto/aes.h declares, read by
// lib/crypto/aes.c, which includes both. A header every build reads is none: an
// extern of a name pal.h defines inline is another platform's function, and so
// is one in the declaring directory.
func (v *includeVisibility) includersReach(file, target string) bool {
	id, ok := v.ids[file]
	if !ok || int(id) >= len(v.includers) || !v.alternative(id) {
		return false
	}
	for _, from := range v.includers[id] {
		dir := factpath.Dir(v.paths[from])
		if dir != target && v.reaches(dir, target) {
			return true
		}
	}
	return false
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
	return reachable[target] || v.context(source)[target]
}

// at sets the file whose facts are resolved next, for context; "" for none.
func (v *includeVisibility) at(file string) {
	if v != nil {
		v.file = file
	}
}

// context is, for the file at names when it lies in source, what every file
// including it reaches beyond what source reaches itself. A header that is not
// self-contained (an architecture's lib/crypto/arm64/aes.h, a vendored header
// that uses the project's types) relies on what the file including it included
// before it. What every includer reaches through its includes is in sight
// whichever one includes it; what only some reach is not. It is the header's
// own: another header of its directory, included elsewhere, lends it nothing.
// Includers count by directory, as reaches does, and the includer's own
// directory does not count: its definitions are not what a header declares
// against (a header's prototype and the source file defining it would both be
// in sight).
func (v *includeVisibility) context(source string) map[string]bool {
	if v.file == "" || factpath.Dir(v.file) != source {
		return nil
	}
	id, ok := v.ids[v.file]
	if !ok || int(id) >= len(v.includers) || len(v.includers[id]) == 0 {
		return nil
	}
	if c, ok := v.ctxCache[v.file]; ok {
		return c
	}
	own, _ := v.placed(source)
	var common map[string]bool
	for _, from := range v.includers[id] {
		dir := factpath.Dir(v.paths[from])
		reach, _ := v.placed(dir)
		if common == nil {
			common = map[string]bool{}
			for d := range reach {
				if !own[d] && d != source {
					common[d] = true
				}
			}
		} else {
			for d := range common {
				if !reach[d] {
					delete(common, d)
				}
			}
		}
		if len(common) == 0 {
			break
		}
	}
	v.ctxCache[v.file] = common
	return common
}

// placed is what source's files reach over the placed includes: the directories,
// and the files as a set of ids.
func (v *includeVisibility) placed(source string) (map[string]bool, []uint64) {
	reachable, ok := v.cache[source]
	if !ok {
		var set []uint64
		reachable, set = v.closure(v.files[source], false, source)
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
		reachable, _ = v.closure(v.files[source], true, source)
		v.maybeCache[source] = reachable
	}
	return reachable[target] || v.context(source)[target]
}

// alternativesReach is whether source's files reach target over the placed
// includes and, for an include the build configures per alternative (generic
// code's <asm/preempt.h>, one per architecture), over the file of every
// alternative source may be built with: its own, when it lies in one (arch/sh
// reads arch/sh's only, and none when arch/sh has none), else each one. What an
// alternative's file includes is read for that alternative alone. Includes the
// index places nowhere near (another tree's copies) are not followed.
func (v *includeVisibility) alternativesReach(source, target string) bool {
	if source == target {
		return true
	}
	if v.altCache == nil {
		v.altCache = map[string][]uint64{}
	}
	reachable, ok := v.altCache[source]
	if !ok {
		reachable = v.alternativesClosure(source)
		v.altCache[source] = reachable
	}
	t, ok := v.dirIDs[target]
	return ok && int(t/64) < len(reachable) && reachable[t/64]&(1<<(uint(t)%64)) != 0
}

// alternativesClosure is the set of directories alternativesReach finds from
// source, as bits over dirOf's directory ids.
func (v *includeVisibility) alternativesClosure(source string) []uint64 {
	type state struct {
		file int32
		alt  int32 // the directory of the alternative the file is read for, -1 for any
	}
	// pick is, per unsure group, source's own candidate or the alternatives it may
	// be built with (each with its directory), before the one a file is read for
	// narrows them.
	type pick struct {
		own  int32
		alts []int32
	}
	picks := map[int32]*pick{}
	pickFor := func(g int32) *pick {
		if p, ok := picks[g]; ok {
			return p
		}
		p := &pick{own: v.ownCandidate(g, source)}
		picks[g] = p
		if p.own >= 0 {
			return p
		}
		// Of the candidates source may be built with, the near ones and those
		// of the largest family of alternatives: one per architecture under
		// arch/*/include/asm, not the tools tree's few under tools/*/asm, even
		// where the architecture source is built for has none of its own.
		largest := v.largestFamily(g)
		if largest == "" {
			return p // no family: none of the candidates is near enough to follow
		}
		family := v.familyOf(g)
		for _, c := range v.groups[g] {
			dir := v.dirName[v.dirOf(c)]
			if v.besideDir(source, v.dirOf(c)) {
				continue // another alternative than the one source is built for
			}
			if family[c] == largest {
				p.alts = append(p.alts, c)
			} else if _, ok := rankRoot(source, dir); ok {
				p.alts = append(p.alts, c)
			}
		}
		return p
	}
	seen := map[state]struct{}{}
	var queue []state
	push := func(s state) {
		if _, ok := seen[s]; !ok {
			seen[s] = struct{}{}
			queue = append(queue, s)
		}
	}
	for _, r := range v.files[source] {
		push(state{r, -1})
	}
	var dirs []uint64
	for len(queue) > 0 {
		cur := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		d := v.dirOf(cur.file)
		for int(d/64) >= len(dirs) {
			dirs = append(dirs, 0)
		}
		dirs[d/64] |= 1 << (uint(d) % 64)
		if int(cur.file) < len(v.edges) {
			for _, next := range v.edges[cur.file] {
				push(state{next, cur.alt})
			}
		}
		if int(cur.file) >= len(v.unsure) {
			continue
		}
		for _, g := range v.unsure[cur.file] {
			p := pickFor(g)
			if p.own >= 0 {
				push(state{p.own, cur.alt})
				continue
			}
			for _, c := range p.alts {
				dir := v.dirOf(c)
				if cur.alt >= 0 && v.besideDir(v.dirName[cur.alt], dir) {
					continue // another alternative than the one the file is built for
				}
				push(state{c, dir})
			}
		}
	}
	return dirs
}

// dirOf is the id of the directory of the file at id, interned in dirIDs and
// dirName.
func (v *includeVisibility) dirOf(id int32) int32 {
	for int(id) >= len(v.fileDir) {
		v.fileDir = append(v.fileDir, -1)
	}
	if d := v.fileDir[id]; d >= 0 {
		return d
	}
	dir := factpath.Dir(v.paths[id])
	if v.dirIDs == nil {
		v.dirIDs = map[string]int32{}
	}
	d, ok := v.dirIDs[dir]
	if !ok {
		d = int32(len(v.dirName))
		v.dirIDs[dir] = d
		v.dirName = append(v.dirName, dir)
	}
	v.fileDir[id] = d
	return d
}

// besideDir is beside(source, the directory at id), cached.
func (v *includeVisibility) besideDir(source string, dir int32) bool {
	key := besideKey{source, dir}
	b, ok := v.besides[key]
	if !ok {
		b = beside(source, v.dirName[dir])
		if v.besides == nil {
			v.besides = map[besideKey]bool{}
		}
		v.besides[key] = b
	}
	return b
}

type besideKey struct {
	source string
	dir    int32
}

// largestFamily is the family of group g's candidates with the most members,
// the first by key among equals; "" when no candidate is in one.
func (v *includeVisibility) largestFamily(g int32) string {
	if l, ok := v.largest[g]; ok {
		return l
	}
	family := v.familyOf(g)
	sizes := map[string]int{}
	for _, c := range v.groups[g] {
		if key := family[c]; key != "" {
			sizes[key]++
		}
	}
	largest := ""
	for key, n := range sizes {
		if largest == "" || n > sizes[largest] || n == sizes[largest] && key < largest {
			largest = key
		}
	}
	if v.largest == nil {
		v.largest = map[int32]string{}
	}
	v.largest[g] = largest
	return largest
}

// familyOf maps each candidate of group g that is one of a family of
// alternatives to the family: the path with the one directory a build
// configures left open (arch/*/include/asm/barrier.h), the largest such family
// the candidate belongs to. A candidate in no family is a copy elsewhere.
func (v *includeVisibility) familyOf(g int32) map[int32]string {
	if f, ok := v.families[g]; ok {
		return f
	}
	group := v.groups[g]
	split := make([][]string, len(group))
	for i, c := range group {
		split[i] = strings.Split(v.paths[c], "/")
	}
	members := map[string]map[int32]bool{}
	for i := range group {
		for j := i + 1; j < len(group); j++ {
			a, b := split[i], split[j]
			if len(a) != len(b) {
				continue
			}
			at := -1
			for k := range a {
				if a[k] != b[k] {
					if at >= 0 {
						at = -2
						break
					}
					at = k
				}
			}
			if at < 0 {
				continue
			}
			key := strings.Join(a[:at], "/") + "/*/" + strings.Join(a[at+1:], "/")
			if members[key] == nil {
				members[key] = map[int32]bool{}
			}
			members[key][group[i]], members[key][group[j]] = true, true
		}
	}
	family := map[int32]string{}
	for key, set := range members {
		for c := range set {
			if old, ok := family[c]; !ok || len(set) > len(members[old]) || len(set) == len(members[old]) && key < old {
				family[c] = key
			}
		}
	}
	if v.families == nil {
		v.families = map[int32]map[int32]string{}
	}
	v.families[g] = family
	return family
}

// beside reports whether dir lies in another tree than source under a directory
// the two share (arch/alpha/include/asm for arch/mips/mm, rankRoot): what is
// built in source reads its own tree's file. A tree under no common directory
// (arch/arm64/include/asm for a generic kernel/sched) may be any build's.
func beside(source, dir string) bool {
	if source == "" || dir == "" || strings.SplitN(source, "/", 2)[0] != strings.SplitN(dir, "/", 2)[0] {
		return false
	}
	_, near := rankRoot(source, dir)
	return !near
}

// declaredInCommon reports whether a header the files of source and of dir both
// include declares name. A header in source itself counts when dir includes it:
// source's own files read it (srcu.h declares what its inline functions call
// and kernel/rcu defines).
func (v *includeVisibility) declaredInCommon(source, dir, name string) bool {
	if v.read == nil {
		return false
	}
	_, x := v.placed(source)
	_, y := v.placed(dir)
	for w := range min(len(x), len(y)) {
		for word := x[w] & y[w]; word != 0; word &= word - 1 {
			if v.declares(int32(w*64+bits.TrailingZeros64(word)), name) {
				return true
			}
		}
	}
	if v.byDir == nil {
		v.byDir = map[string][]int32{}
		for id, p := range v.paths {
			v.byDir[factpath.Dir(p)] = append(v.byDir[factpath.Dir(p)], int32(id))
		}
	}
	for _, id := range v.byDir[source] {
		if int(id/64) < len(y) && y[id/64]&(1<<(uint(id)%64)) != 0 && v.declares(id, name) {
			return true
		}
	}
	// A header source's files include by a bare name only one file has counts
	// when dir's files include it.
	for _, id := range v.lone[source] {
		if int(id/64) < len(y) && y[id/64]&(1<<(uint(id)%64)) != 0 && v.declares(id, name) {
			return true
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
// #define line, so neither counts. Functions declared through a typedef of a
// function type (`fs_param_type fs_param_is_bool, fs_param_is_u32;`) count too
// (typedefDeclaredNames).
func declaredNames(src []byte) []string {
	out := append(typedefDeclaredNames(src), macroDeclaredNames(src)...)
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

var (
	blockComment = regexp.MustCompile(`(?s)/\*.*?\*/`)
	lineComment  = regexp.MustCompile(`//[^\n]*`)
	// funcTypedef is a typedef of a function type: `typedef int name(`, not
	// `typedef int (*name)(`, which is a pointer.
	funcTypedef = regexp.MustCompile(`\btypedef\s+[\w\s*]+?[\s*](\w+)\s*\(`)
)

// typedefDeclaredNames are the functions src declares through a typedef of a
// function type it makes: `typedef int fs_param_type(...);` and then
// `fs_param_type fs_param_is_bool, fs_param_is_u32;` declares two functions.
func typedefDeclaredNames(src []byte) []string {
	if !bytes.Contains(src, []byte("typedef")) {
		return nil
	}
	text := lineComment.ReplaceAll(blockComment.ReplaceAll(src, nil), nil)
	var out []string
	for _, m := range funcTypedef.FindAllSubmatch(text, -1) {
		decl := regexp.MustCompile(`(?m)(?:^|[;{}])\s*(?:extern\s+)?` + regexp.QuoteMeta(string(m[1])) + `\s+([\w\s,]+);`)
		for _, d := range decl.FindAllSubmatch(text, -1) {
			for _, name := range strings.Split(string(d[1]), ",") {
				if name = strings.TrimSpace(name); name != "" && !strings.ContainsAny(name, " \t\n") && !keywords[name] {
					out = append(out, name)
				}
			}
		}
	}
	return out
}

// macroDeclaration is a line that declares a function through a macro the
// header's includer defines to make the declaration:
// `MONO_API_FUNCTION(MonoObject*, mono_runtime_invoke, (MonoMethod *m, ...))`
// under `#define MONO_API_FUNCTION(ret,name,args) MONO_API ret name args;`. The
// name is the argument followed by a parenthesized parameter list.
var macroDeclaration = regexp.MustCompile(`(?m)^[ \t]*[A-Z][A-Z0-9_]*[ \t]*\((?:[^(),;{}]*,)+[ \t]*([A-Za-z_]\w*)[ \t]*,[ \t]*\(`)

// macroDeclaredNames are the functions src declares through macroDeclaration.
func macroDeclaredNames(src []byte) []string {
	var out []string
	for _, m := range macroDeclaration.FindAllSubmatch(src, -1) {
		if name := string(m[1]); !keywords[name] {
			out = append(out, name)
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
	var commonDirs map[string]bool
	for i, c := range v.groups[g] {
		dirs, set := v.closure([]int32{c}, false, "")
		if i == 0 {
			common, commonDirs = set, dirs
			continue
		}
		for w := range common {
			common[w] &= set[w]
		}
		for d := range commonDirs {
			if !dirs[d] {
				delete(commonDirs, d)
			}
		}
	}
	dirs := make([]string, 0, len(commonDirs))
	for d := range commonDirs {
		dirs = append(dirs, d)
	}
	v.certainDirs[g] = dirs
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

// dirsOf is the directories every candidate of group g reaches, computed with
// certainOf.
func (v *includeVisibility) dirsOf(g int32) []string {
	v.certainOf(g)
	return v.certainDirs[g]
}

// ownCandidate is the candidate of group g that lies in the tree a translation
// unit in tu is built for, -1 when none does or the unit's includes disagree. A
// file under arch/arm whose generic header includes <asm/spinlock.h> is built
// for arm and reads arch/arm/include/asm/spinlock.h; so is a driver that
// includes <asm/rsi.h>, which only arch/arm64 has. The tree is the most
// directories, two at least, that tu or a header its files include directly
// shares with one candidate alone.
func (v *includeVisibility) ownCandidate(g int32, tu string) int32 {
	if tu == "" {
		return -1
	}
	key := ownKey{g, tu}
	if c, ok := v.owns[key]; ok {
		return c
	}
	c := v.findOwnCandidate(g, tu)
	if v.owns == nil {
		v.owns = map[ownKey]int32{}
	}
	v.owns[key] = c
	return c
}

type ownKey struct {
	group int32
	tu    string
}

func (v *includeVisibility) findOwnCandidate(g int32, tu string) int32 {
	found := int32(-1)
	for _, dir := range v.unitDirs(tu) {
		c := v.nearestCandidate(g, dir)
		if c < 0 {
			continue
		}
		if found >= 0 && found != c {
			return -1
		}
		found = c
	}
	if found < 0 {
		return v.namedCandidate(g, tu)
	}
	return found
}

// namedCandidate is the one candidate of group g whose directory has a component
// that tu's path names and no other candidate's has: debug/ee/arm64's
// "cgencpu.h" is vm/arm64's, of the copies under vm/amd64, vm/arm64 and the
// rest. -1 when no candidate or several are named.
func (v *includeVisibility) namedCandidate(g int32, tu string) int32 {
	in := map[string]int{} // component -> how many candidates have it
	for _, c := range v.groups[g] {
		seen := map[string]bool{}
		for _, part := range splitDir(factpath.Dir(v.paths[c])) {
			if !seen[part] {
				seen[part] = true
				in[part]++
			}
		}
	}
	found := int32(-1)
	for _, c := range v.groups[g] {
		for _, part := range splitDir(factpath.Dir(v.paths[c])) {
			if in[part] != 1 || !slices.Contains(splitDir(tu), part) {
				continue
			}
			if found >= 0 && found != c {
				return -1
			}
			found = c
		}
	}
	return found
}

// unitDirs is tu and the directories of the files its files include directly.
func (v *includeVisibility) unitDirs(tu string) []string {
	if dirs, ok := v.units[tu]; ok {
		return dirs
	}
	dirs := []string{tu}
	for _, f := range v.files[tu] {
		if int(f) >= len(v.edges) {
			continue
		}
		for _, t := range v.edges[f] {
			if d := factpath.Dir(v.paths[t]); !slices.Contains(dirs, d) {
				dirs = append(dirs, d)
			}
		}
	}
	v.units[tu] = dirs
	return dirs
}

// nearestCandidate is the one candidate of group g that shares the most
// directories, two at least, with dir; -1 when none or several do.
func (v *includeVisibility) nearestCandidate(g int32, dir string) int32 {
	parts := splitDir(dir)
	best, found, tied := 1, int32(-1), false
	for _, c := range v.groups[g] {
		cand := splitDir(factpath.Dir(v.paths[c]))
		n := 0
		for n < len(parts) && n < len(cand) && parts[n] == cand[n] {
			n++
		}
		switch {
		case n > best:
			best, found, tied = n, c, false
		case n == best && found >= 0:
			tied = true
		}
	}
	if tied {
		return -1
	}
	return found
}

// closure is the set of directories of the files roots reach by including, and
// the files themselves, over the placed includes and, with maybe, the unplaced
// ones too. tu is the directory of the roots, for the candidate of a configured
// include its tree builds (ownCandidate).
func (v *includeVisibility) closure(roots []int32, maybe bool, tu string) (map[string]bool, []uint64) {
	set := make([]uint64, (len(v.paths)+63)/64)
	has := func(id int32) bool { return set[id/64]&(1<<(uint(id)%64)) != 0 }
	mark := func(id int32) { set[id/64] |= 1 << (uint(id) % 64) }
	queue := append([]int32(nil), roots...)
	for _, r := range roots {
		mark(r)
	}
	reached := make([]uint64, len(set))
	var groupDirs []string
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
				if own := v.ownCandidate(g, tu); own >= 0 {
					visit(own)
					continue
				}
				for _, next := range v.certainOf(g) {
					visit(next)
				}
				groupDirs = append(groupDirs, v.dirsOf(g)...)
			}
		}
	}
	dirs := map[string]bool{}
	for _, d := range groupDirs {
		dirs[d] = true
	}
	for w, word := range reached {
		for word != 0 {
			b := bits.TrailingZeros64(word)
			word &^= 1 << uint(b)
			dirs[factpath.Dir(v.paths[w*64+b])] = true
		}
	}
	return dirs, reached
}
