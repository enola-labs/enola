package check

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"sort"
	"strings"
)

// Annotations renders every positioned finding as an entry the host shows on
// the diff: Buildkite markdown grouped by file, or GitHub workflow commands.
// Findings without a position are counted at the end, never placed, so a
// module-level finding stays in the summary instead of being pinned to a
// line nobody wrote. Baseline-side findings are counted the same way: their
// line is the baseline's, and pinning them to the current tree at that line
// points at whatever sits there today. link is an optional base URL of the
// pull request's files view; with it each Buildkite entry links the line in
// the diff.
//
// repo, when set, names the one graded repository the host shows: a cluster's
// check runs in the CI of one member, and the host resolves every path against
// that member's checkout. See scoped.
func (v Verdict) Annotations(host Host, link, repo string) ([]byte, error) {
	if repo != "" && !slices.Contains(v.Repositories(), repo) {
		return nil, fmt.Errorf("no repository %q in this check; repositories: %s", repo, strings.Join(v.Repositories(), ", "))
	}
	switch host {
	case HostBuildkite:
		return []byte(v.buildkiteAnnotations(link, repo)), nil
	case HostGitHub:
		return []byte(v.githubAnnotations(repo)), nil
	}
	return nil, fmt.Errorf("unknown host %q", host)
}

// Repositories are the labels of the repositories the verdict was graded over,
// in the order they were indexed: the names Annotations accepts as repo.
func (v Verdict) Repositories() []string {
	out := make([]string, 0, len(v.sources.members))
	for _, m := range v.sources.members {
		out = append(out, m.label)
	}
	return out
}

// entry is one annotation a host writer prints: the placement, and the path
// the host opens for it.
type entry struct {
	placed
	path string
}

// annotations are what both host writers print: the entries in order, how many
// findings have no position, and, scoped to one repository, where the findings
// that sit only in other repositories are.
type annotations struct {
	entries   []entry
	unplaced  int
	elsewhere []string
}

func (v Verdict) annotations(repo string) annotations {
	if repo != "" {
		return v.scoped(repo)
	}
	var a annotations
	for _, p := range v.placements() {
		if !p.located || p.bucket.baseline {
			a.unplaced++
			continue
		}
		a.entries = append(a.entries, entry{placed: p, path: v.sources.hostPath(p.evidence.File)})
	}
	return a
}

// scoped is annotations for the checkout of one repository. Placing a finding
// on its first evidence row serves a single repository, but a cluster's finding
// often cites rows in several: a route that lost its last caller names the
// server route and the client call site that was removed, and the pull request
// in the client's repository is the one that should carry it. So every row in
// repo is annotated, with its path relative to repo's root wherever the check
// runs, and a finding with no row there is named, with its repository, in the
// closing note instead of being pinned to a file this checkout does not have.
func (v Verdict) scoped(repo string) annotations {
	var a annotations
	for _, p := range v.placements() {
		if p.bucket.baseline {
			a.unplaced++
			continue
		}
		seen := map[string]bool{}
		mine := 0
		for _, ev := range p.finding.Evidence {
			if ev.Line <= 0 || ev.File == "" {
				continue
			}
			f, ok := v.sources.locate(ev.File)
			if !ok || f.member.label != repo {
				continue
			}
			key := fmt.Sprintf("%s:%d", f.rel, ev.Line)
			if seen[key] {
				continue
			}
			seen[key] = true
			at := p
			at.evidence = ev
			a.entries = append(a.entries, entry{placed: at, path: f.rel})
			mine++
		}
		switch {
		case mine > 0:
		case p.located:
			where := fmt.Sprintf("%s:%d", p.evidence.File, p.evidence.Line)
			if f, ok := v.sources.locate(p.evidence.File); ok {
				where = fmt.Sprintf("%s: %s:%d", f.member.label, f.rel, p.evidence.Line)
			}
			a.elsewhere = append(a.elsewhere, fmt.Sprintf("%s (%s)", where, ruleOf(p.finding)))
		default:
			a.unplaced++
		}
	}
	// A finding annotated on several rows is listed once per row, so the rows
	// are put back in the order placements keeps: bucket, then file and line.
	order := map[string]int{}
	for i, b := range v.buckets() {
		order[b.name] = i
	}
	sort.SliceStable(a.entries, func(i, j int) bool {
		x, y := a.entries[i], a.entries[j]
		if order[x.bucket.name] != order[y.bucket.name] {
			return order[x.bucket.name] < order[y.bucket.name]
		}
		if x.path != y.path {
			return x.path < y.path
		}
		return x.evidence.Line < y.evidence.Line
	})
	return a
}

// closing is the note both hosts end with when something was not placed.
func (a annotations) closing() []string {
	var out []string
	if a.unplaced > 0 {
		out = append(out, fmt.Sprintf("%s without a position %s in the summary.", plural(a.unplaced, "finding", "findings"), plural1(a.unplaced, "stays", "stay")))
	}
	if len(a.elsewhere) > 0 {
		out = append(out, fmt.Sprintf("%s in other repositories %s in the summary: %s.",
			plural(len(a.elsewhere), "finding", "findings"), plural1(len(a.elsewhere), "stays", "stay"), strings.Join(a.elsewhere, "; ")))
	}
	return out
}

// entryLine is the one sentence both hosts show for a finding: the bucket,
// the rule, the title, the reason, and the cut when the explainer computed one.
func (v Verdict) entryLine(p placed) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[%s] %s: %s", p.bucket.name, ruleOf(p.finding), oneLine(p.finding.Title))
	if r := reasonOf(p.finding); r != "" {
		fmt.Fprintf(&b, " Because: %s", r)
	}
	if a := actionOf(p.finding); a != "" {
		fmt.Fprintf(&b, " Action: %s", a)
	}
	if e := v.excuseOf(p.bucket.name, p.finding); e != "" {
		fmt.Fprintf(&b, " (%s)", e)
	}
	return b.String()
}

func (v Verdict) buildkiteAnnotations(link, repo string) string {
	var sb strings.Builder
	file := ""
	a := v.annotations(repo)
	for _, e := range a.entries {
		if e.path != file {
			if file != "" {
				sb.WriteString("\n")
			}
			fmt.Fprintf(&sb, "### %s\n\n", e.path)
			file = e.path
		}
		where := fmt.Sprintf("%s:%d", e.path, e.evidence.Line)
		if link != "" {
			where = fmt.Sprintf("[%s](%s)", where, diffAnchor(link, e.path, e.evidence.Line))
		}
		fmt.Fprintf(&sb, "- %s %s\n", where, v.entryLine(e.placed))
	}
	closing := a.closing()
	if len(a.entries) == 0 && len(closing) == 0 {
		sb.WriteString("No findings.\n")
	}
	if len(closing) > 0 && len(a.entries) > 0 {
		sb.WriteString("\n")
	}
	for _, line := range closing {
		sb.WriteString(line + "\n")
	}
	return sb.String()
}

// diffAnchor is the anchor GitHub gives a file in a pull request's files view:
// the hex SHA-256 of its path, with the line on the right-hand side.
func diffAnchor(base, path string, line int) string {
	sum := sha256.Sum256([]byte(path))
	return fmt.Sprintf("%s#diff-%sR%d", strings.TrimRight(base, "/"), hex.EncodeToString(sum[:]), line)
}

// Workflow commands are one line each, so the grammar escapes what would end
// the line or the property list. The data and the property values escape
// different sets; both tables are the ones GitHub's toolkit documents.
var (
	commandData       = strings.NewReplacer("%", "%25", "\r", "%0D", "\n", "%0A")
	commandProperties = strings.NewReplacer("%", "%25", "\r", "%0D", "\n", "%0A", ":", "%3A", ",", "%2C")
)

func (v Verdict) githubAnnotations(repo string) string {
	var sb strings.Builder
	a := v.annotations(repo)
	for _, e := range a.entries {
		p := e.placed
		command := map[string]string{levelError: "error", levelWarning: "warning", levelNote: "notice"}[p.bucket.level]
		props := []string{
			"file=" + commandProperties.Replace(e.path),
			fmt.Sprintf("line=%d", p.evidence.Line),
		}
		if p.evidence.EndLine >= p.evidence.Line && p.evidence.EndLine > 0 {
			props = append(props, fmt.Sprintf("endLine=%d", p.evidence.EndLine))
		}
		if p.evidence.Column > 0 {
			props = append(props, fmt.Sprintf("col=%d", p.evidence.Column))
		}
		if p.evidence.EndColumn > 0 {
			props = append(props, fmt.Sprintf("endColumn=%d", p.evidence.EndColumn))
		}
		props = append(props, "title="+commandProperties.Replace(ruleOf(p.finding)))
		fmt.Fprintf(&sb, "::%s %s::%s\n", command, strings.Join(props, ","), commandData.Replace(v.entryLine(p)))
	}
	for _, line := range a.closing() {
		fmt.Fprintf(&sb, "::notice ::%s\n", commandData.Replace(line))
	}
	return sb.String()
}

// plural1 picks the verb that agrees with a count: one finding stays, two stay.
func plural1(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
