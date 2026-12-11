package resolve

import (
	"sort"
	"strings"

	"github.com/enola-labs/enola/internal/facts"
)

// scopedQuery is the parsed form of a node-resolution input that may carry
// scoping prefixes (repo:, kind:, file:) to disambiguate an otherwise-ambiguous
// substring term. A plain input with no recognized prefix yields a scopedQuery
// whose Term equals the input and whose scope fields are empty, preserving the
// legacy substring-match behavior.
type scopedQuery struct {
	Repo       string   // repo:<label>          — exact repo-label filter
	Kinds      []string // kind:<fact-kind>      — fact-kind filter (module, symbol, ...)
	SymbolKind string   // kind:<symbol-kind>    — post-filter on Props["symbol_kind"] (struct, interface, ...)
	FilePrefix string   // file:<path-prefix>    — file path prefix filter
	Term       string   // the remaining bare substring search term
}

// symbolKinds classifies a kind: value that additionally constrains
// Props["symbol_kind"] (which QueryOpts has no dedicated field for).
var symbolKinds = map[string]bool{
	facts.SymbolFunc: true, facts.SymbolMethod: true, facts.SymbolGetter: true,
	facts.SymbolStruct: true, facts.SymbolInterface: true, facts.SymbolType: true,
	facts.SymbolClass: true, facts.SymbolVariable: true, facts.SymbolConstant: true,
}

// parseScopedQuery splits an input into optional scope filters and a bare term.
//
// Two syntaxes are accepted (and may be mixed):
//   - Keyword tokens, space-separated:   "repo:golf kind:struct Currency"
//   - Slash sugar inside a value:        "repo:golf/subtenant", "kind:symbol/Currency",
//     "file:/domain//Currency"
//
// A token is treated as scoped only when it begins with exactly "repo:", "kind:",
// or "file:" followed by a non-empty value; anything else is part of the term.
func parseScopedQuery(input string) scopedQuery {
	var sq scopedQuery
	var terms []string

	for _, tok := range strings.Fields(input) {
		key, val, ok := splitScopeToken(tok)
		if !ok {
			terms = append(terms, tok)
			continue
		}
		switch key {
		case "repo":
			// "golf/subtenant" → repo "golf", remainder narrows the term.
			label, rest := splitOnce(val, "/")
			sq.Repo = label
			if rest != "" {
				terms = append(terms, rest)
			}
		case "kind":
			// "symbol/Currency" → kind "symbol", remainder narrows the term.
			k, rest := splitOnce(val, "/")
			k = strings.ToLower(k)
			if symbolKinds[k] {
				sq.SymbolKind = k
				sq.Kinds = append(sq.Kinds, facts.KindSymbol)
			} else if k != "" {
				sq.Kinds = append(sq.Kinds, k)
			}
			if rest != "" {
				terms = append(terms, rest)
			}
		case "file":
			// "/domain//Currency" → prefix "domain", remainder narrows the term.
			prefix, rest := splitOnce(val, "//")
			sq.FilePrefix = strings.TrimPrefix(prefix, "/")
			if rest != "" {
				terms = append(terms, rest)
			}
		}
	}

	sq.Term = strings.Join(terms, " ")
	return sq
}

// splitScopeToken recognizes "<key>:<value>" where key is one of the scope
// keywords and value is non-empty. Returns ok=false otherwise.
func splitScopeToken(tok string) (key, val string, ok bool) {
	colon := strings.IndexByte(tok, ':')
	if colon <= 0 || colon == len(tok)-1 {
		return "", "", false
	}
	key = strings.ToLower(tok[:colon])
	switch key {
	case "repo", "kind", "file":
		return key, tok[colon+1:], true
	}
	return "", "", false
}

// splitOnce splits s on the first occurrence of sep, returning the left part and
// the remainder (without sep). When sep is absent, rest is empty.
func splitOnce(s, sep string) (left, rest string) {
	if i := strings.Index(s, sep); i >= 0 {
		return s[:i], s[i+len(sep):]
	}
	return s, ""
}

// ScoredCandidate is a ranked resolution candidate surfaced when a name is
// ambiguous, so callers can pick the right one or trust the auto-pick.
type ScoredCandidate struct {
	Name  string  `json:"name"`
	Kind  string  `json:"kind"`
	Repo  string  `json:"repo,omitempty"`
	File  string  `json:"file,omitempty"`
	Score float64 `json:"score"`
}

// matchTier classifies how directly a fact's name answers the term, as a coarse
// rank that dominates the finer per-kind tweaks in scoreCandidate. This is the
// key intent signal: a fact whose short name IS the term (suffix-exact) must
// always outrank one that merely contains the term as a substring, regardless of
// kind. 2 = whole-name exact, 1 = suffix-exact (any natural short name — see
// shortNames), 0 = substring.
func matchTier(name, term string) int {
	if term == "" {
		return 0
	}
	n := strings.ToLower(name)
	if n == term {
		return 2
	}
	if HasShortName(n, term) || isQualifiedSuffix(n, term) {
		return 1
	}
	return 0
}

// caseBonus is what a tier-1 or tier-2 match gains when it also matches the term's
// case as typed. It is larger than the kind and scope tweaks put together cannot
// undo (a method spelled as typed beats a type that merely folds to it) and small
// enough that a tier-1 match with every bonus stays below any tier-2 match.
const caseBonus = 0.3

// matchesCase reports whether name answers term as typed, case included: the whole
// name, a short name, or a package-qualified suffix. Tiers fold case, so "EdgeRoles"
// and "edgeRoles" tie for either spelling; this is what tells them apart.
func matchesCase(name, term string) bool {
	return term != "" && (name == term || HasShortName(name, term) || isQualifiedSuffix(name, term))
}

// directness is the match tier, raised half a step for a match that keeps the
// term's case. pickConfidence reads a strictly more direct top candidate as decisive.
func directness(name, term string) float64 {
	d := float64(matchTier(name, strings.ToLower(term)))
	if d >= 1 && matchesCase(name, term) {
		d += 0.5
	}
	return d
}

// HasShortName reports whether term equals any of lowerName's natural short-name
// forms (see shortNames). lowerName must already be lowercased.
func HasShortName(lowerName, term string) bool {
	for _, seg := range shortNames(lowerName) {
		if seg == term {
			return true
		}
	}
	return false
}

// isQualifiedSuffix reports whether term is a suffix of lowerName that begins on a
// package/path boundary, so a package-qualified term like "ticket.Repository"
// matches ".../ticket.Repository" but not ".../contracts.Repository". This lets a
// caller disambiguate an otherwise-common short name (e.g. "Repository") by
// prefixing its package. lowerName must already be lowercased.
func isQualifiedSuffix(lowerName, term string) bool {
	if len(term) >= len(lowerName) || !strings.HasSuffix(lowerName, term) {
		return false
	}
	b := lowerName[len(lowerName)-len(term)-1]
	return b == '.' || b == '/'
}

// codeExtensions are source-file extensions stripped from a path basename when
// deriving its short name, so a file fact resolves by its base name (e.g.
// "golf/internal/http/auth_routes.go" → "auth_routes"). Restricted to a known set
// so a dotted symbol member (e.g. "pkg.Server.New") is never mistaken for a file
// with extension ".New".
var codeExtensions = map[string]bool{
	"go": true, "ts": true, "tsx": true, "js": true, "jsx": true, "mjs": true, "cjs": true,
	"py": true, "rb": true, "kt": true, "kts": true, "java": true, "swift": true,
	"c": true, "cc": true, "cpp": true, "h": true, "hpp": true, "cs": true, "rs": true,
	"php": true, "scala": true, "m": true, "mm": true, "metal": true,
}

// shortNames returns the natural "short name" forms a term may match as a
// suffix-exact hit (tier 1), all lowercased. It covers the three naming
// conventions Enola fact names use:
//   - dotted symbol member ("pkg.Type.method"     → "method")
//   - path basename        ("internal/domain/x"   → "x")
//   - file basename        (".../auth_routes.go"  → "auth_routes", ext stripped)
//
// lowerName must already be lowercased.
func shortNames(lowerName string) []string {
	forms := make([]string, 0, 3)
	if i := strings.LastIndexByte(lowerName, '.'); i >= 0 {
		forms = append(forms, lowerName[i+1:]) // dotted member (or bare extension)
	}
	base := lowerName
	if i := strings.LastIndexByte(lowerName, '/'); i >= 0 {
		base = lowerName[i+1:]
		forms = append(forms, base) // path basename (with any extension)
	}
	if i := strings.LastIndexByte(base, '.'); i > 0 && codeExtensions[base[i+1:]] {
		forms = append(forms, base[:i]) // file basename, source extension stripped
	}
	return forms
}

// scoreCandidate assigns a heuristic relevance score (higher is better). The
// match tier (whole-name/suffix/substring) dominates via a large weight, so kind
// and scope bonuses only break ties WITHIN a tier — a struct that merely contains
// the term can never outrank a method whose name exactly is the term.
func scoreCandidate(f facts.Fact, sq scopedQuery) float64 {
	term := strings.ToLower(sq.Term)
	score := float64(matchTier(f.Name, term)) // 0, 1, or 2 — dominant term
	if score >= 1 && matchesCase(f.Name, sq.Term) {
		score += caseBonus
	}

	// Within-tier tie-breakers (small relative to the tier step of 1.0).
	switch sk, _ := f.PropAny("symbol_kind").(string); sk {
	case facts.SymbolStruct, facts.SymbolClass, facts.SymbolInterface, facts.SymbolType:
		score += 0.15 // type-level: the usual target of a bare name
	case facts.SymbolFunc, facts.SymbolMethod, facts.SymbolGetter:
		score -= 0.15 // members are slightly less likely for a bare name
	}
	if f.Kind == facts.KindModule {
		score += 0.1
	}
	// A generated stub restates a declaration made elsewhere; the declaration is
	// the node with edges.
	if f.PropBool("generated") {
		score -= 0.2
	}
	if sq.Repo != "" && strings.EqualFold(f.Repo, sq.Repo) {
		score += 0.15
	}
	if sq.FilePrefix != "" && strings.HasPrefix(f.File, sq.FilePrefix) {
		score += 0.1
	}
	return score
}

// scored is a fact with the score scoreCandidate gave it, and how directly the term
// names it (directness).
type scored struct {
	fact   facts.Fact
	score  float64
	direct float64
}

// newScored scores f for sq.
func newScored(f facts.Fact, sq scopedQuery) scored {
	return scored{fact: f, score: scoreCandidate(f, sq), direct: directness(f.Name, sq.Term)}
}

// before orders candidates best first. Directness decides first: the match tier, and
// within it the name that keeps the term's case as typed. The score only orders what
// that leaves equal. A case bonus inside the score could not do this: the kind
// tweaks between a function and a class swing as far as any bonus that stays
// below the next tier, so `fooBar` typed exactly tied the class `FooBar`. Score
// decides next. Among equals the shorter name wins, as the one the term covers more of, and name, kind, file, repo and line make
// the order total. It must never fall back to the order facts sit in the store: that
// order is extraction order in a graph just generated and file order in the same
// graph read back from disk, so a tie left to it picks a different node on each.
func (a scored) before(b scored) bool {
	if a.direct != b.direct {
		return a.direct > b.direct
	}
	if a.score != b.score {
		return a.score > b.score
	}
	if len(a.fact.Name) != len(b.fact.Name) {
		return len(a.fact.Name) < len(b.fact.Name)
	}
	if a.fact.Name != b.fact.Name {
		return a.fact.Name < b.fact.Name
	}
	if a.fact.Kind != b.fact.Kind {
		return a.fact.Kind < b.fact.Kind
	}
	if a.fact.File != b.fact.File {
		return a.fact.File < b.fact.File
	}
	if a.fact.Repo != b.fact.Repo {
		return a.fact.Repo < b.fact.Repo
	}
	return a.fact.Line < b.fact.Line
}

// keepBest sorts in place, best first, drops every repeat of a name after its best
// fact, and cuts the result to limit.
func keepBest(in []scored, limit int) []scored {
	sort.Slice(in, func(i, j int) bool { return in[i].before(in[j]) })
	seen := make(map[string]struct{}, min(len(in), limit))
	out := in[:0]
	for _, c := range in {
		if _, dup := seen[c.fact.Name]; dup {
			continue
		}
		seen[c.fact.Name] = struct{}{}
		out = append(out, c)
		if len(out) == limit {
			break
		}
	}
	return out
}

// rankCandidates scores facts and sorts them best first, in the order before defines.
func rankCandidates(results []facts.Fact, sq scopedQuery) []ScoredCandidate {
	all := make([]scored, 0, len(results))
	for _, r := range results {
		all = append(all, newScored(r, sq))
	}
	sort.Slice(all, func(i, j int) bool { return all[i].before(all[j]) })
	ranked := make([]ScoredCandidate, 0, len(all))
	for _, c := range all {
		ranked = append(ranked, ScoredCandidate{
			Name:  c.fact.Name,
			Kind:  c.fact.Kind,
			Repo:  c.fact.Repo,
			File:  c.fact.File,
			Score: c.score,
		})
	}
	return ranked
}

// pickConfidence expresses how decisively the top candidate beats the runner-up
// in [0,1]. A candidate that is strictly more direct than the runner-up (a higher
// match tier, or the same tier and the only one keeping the term's case) is
// decisive: the term names it more directly than anything else → high confidence.
// Otherwise confidence is top/(top+runnerUp): a lone candidate scores 1.0, an even
// tie 0.5.
func pickConfidence(ranked []ScoredCandidate, term string) float64 {
	if len(ranked) == 0 || ranked[0].Score <= 0 {
		return 0
	}
	if len(ranked) == 1 {
		return 1
	}
	if directness(ranked[0].Name, term) > directness(ranked[1].Name, term) {
		return 0.9 // sole most direct match: clearly the intended target
	}
	top, runnerUp := ranked[0].Score, ranked[1].Score
	if runnerUp < 0 {
		runnerUp = 0
	}
	denom := top + runnerUp
	if denom <= 0 {
		return 0
	}
	return top / denom
}

// lastSegment returns the substring after the final ".", or the whole string.
func lastSegment(name string) string {
	if i := strings.LastIndex(name, "."); i >= 0 {
		return name[i+1:]
	}
	return name
}
