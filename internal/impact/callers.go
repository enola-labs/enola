package impact

import (
	"fmt"
	"slices"
	"strings"

	"github.com/enola-labs/enola/internal/endpoint"
	"github.com/enola-labs/enola/internal/facts"
)

// withCallers fills in Callers, the client code calling the endpoints report lists,
// and adds each caller's repository other than its endpoint's to CrossRepoImpact.
func withCallers(store *facts.Store, report Report, find endpoint.CallerFinder) Report {
	if len(report.Endpoints) == 0 {
		return report
	}
	type at struct {
		repo, method, path, file string
		line                     int
	}
	want := map[at]bool{}
	served := map[string]bool{} // repositories serving a listed endpoint
	for _, e := range report.Endpoints {
		want[at{e.Repo, e.Method, e.Path, e.File, e.Line}] = true
		served[e.Repo] = true
	}
	var servers []facts.Fact
	for _, rt := range store.ByKind(facts.KindRoute) {
		if want[at{rt.Repo, rt.PropString("method"), rt.Name, rt.File, rt.Line}] {
			servers = append(servers, rt)
		}
	}
	if len(servers) == 0 {
		return report
	}
	report.Callers = endpoint.Callers(store, find(servers))

	repos := slices.Clone(report.CrossRepoImpact)
	for _, c := range report.Callers {
		if c.Repo != "" && !served[c.Repo] && !slices.Contains(repos, c.Repo) {
			repos = append(repos, c.Repo)
		}
	}
	if len(repos) == len(report.CrossRepoImpact) {
		return report
	}
	slices.Sort(repos)
	const spans = " — spans repos: "
	summary := report.Summary
	if i := strings.Index(summary, spans); i >= 0 {
		// The suffix runs to the next " — " part, or to the end.
		rest := summary[i+len(spans):]
		tail := ""
		if j := strings.Index(rest, " — "); j >= 0 {
			tail = rest[j:]
		}
		summary = summary[:i] + spans + strings.Join(repos, ", ") + tail
	} else if report.TotalDependents == 0 {
		// The walk found nothing, and the callers are all there is.
		summary = "No dependents in the code graph; called from other repos: " + strings.Join(repos, ", ")
	} else {
		summary += spans + strings.Join(repos, ", ")
	}
	report.Summary = summary
	report.CrossRepoImpact = repos
	return report
}

// CallerLines renders Callers, a heading and one line per file, at most max of
// them; nil when there are none.
func (r Report) CallerLines(max int) []string {
	if len(r.Callers) == 0 {
		return nil
	}
	out := []string{fmt.Sprintf("Called by clients (%d file%s)", len(r.Callers), map[bool]string{true: "", false: "s"}[len(r.Callers) == 1])}
	for i, c := range r.Callers {
		if i == max {
			out = append(out, fmt.Sprintf("… %d more files (output_mode=full lists every one)", len(r.Callers)-max))
			break
		}
		line := c.File
		if c.Repo != "" && !strings.HasPrefix(c.File, c.Repo+"/") {
			line = c.Repo + ": " + line
		}
		if len(c.Symbols) > 0 {
			line += " — " + strings.Join(c.Symbols, ", ")
		}
		switch {
		case c.NeverRuns:
			line += " (no call there runs)"
		case c.ReachUnknown:
			line += " (whether the call runs is unknown)"
		}
		out = append(out, line)
	}
	return out
}
