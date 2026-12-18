package diff

import (
	"fmt"
	"sort"
	"strings"

	"github.com/enola-labs/enola/internal/facts"
)

// LostCallerTitlePrefix starts the title of the finding a server route earns when
// it loses its last client caller between the baseline and the current snapshot.
const LostCallerTitlePrefix = "Endpoint lost its last caller: "

// lostCallerSource is the explainer the finding is filed under, so that
// --fail-on unused-routes grades it with the candidates that explainer reports.
const lostCallerSource = "unused-routes"

// lostCallerConfidence matches the unused-routes candidates: the snapshot cannot
// see consumers outside it, and losing the last caller it can see is the same claim.
const lostCallerConfidence = 0.6

// The cross-repo verdicts the unmatched-routes binder writes on a server route.
// Spelled here rather than imported, because the diff does not depend on a linker;
// TestLostCaller_PropNamesMatchBinder keeps the two in step.
const (
	propUnmatchedByClients = "unmatched_by_clients"
	propMatchedByClients   = "matched_by_clients"
)

// lostCallerFindings derives one new finding per server route that a client
// matched in the baseline and no client matches now.
//
// The unused-routes explainer reports a backend's unmatched routes as one finding
// per repository, titled by counts, so the route that lost its caller only moves a
// number inside a finding the diff already paired: it surfaces as altered, which
// is never graded. Reporting it per route belongs here rather than in the explainer,
// because only a pair of snapshots can say a route WENT unmatched, and an explainer
// that emitted one finding per unmatched route would report every standing one.
//
// Quiet on purpose for a route new in the current snapshot (backend first is a
// normal order of work), one the baseline already had unmatched or never judged,
// and one that was removed. Quiet as a whole when a repository the baseline
// measured is missing from the current snapshot: a caller in a dropped client is
// no longer measured, which is not the same as gone, and the comparability check
// already declines that pair.
func lostCallerFindings(d *SnapshotDiff, baseline, current *facts.Snapshot) []facts.Insight {
	if baseline == nil || current == nil || len(droppedRepos(baseline, current)) > 0 {
		return nil
	}
	var lost []facts.Fact
	for _, c := range d.FactsChanged {
		if c.Before.Kind != facts.KindRoute || isClientRoute(c.Before) || isClientRoute(c.After) {
			continue
		}
		if c.Before.PropAny(propMatchedByClients) != true || c.Before.PropAny(propUnmatchedByClients) == true {
			continue
		}
		if c.After.PropAny(propUnmatchedByClients) != true {
			continue
		}
		lost = append(lost, c.After)
	}
	if len(lost) == 0 {
		return nil
	}
	callers := baselineCallers(baseline, lost)
	out := make([]facts.Insight, 0, len(lost))
	for _, r := range lost {
		out = append(out, lostCallerInsight(r, callers[serverRouteRef(r.Repo, routeMethod(r), r.Name, r.File)]))
	}
	return out
}

func isClientRoute(f facts.Fact) bool {
	return f.PropAny(facts.PropRole) == facts.RoleClient
}

func routeMethod(f facts.Fact) string {
	m, _ := f.PropAny("method").(string)
	return m
}

func serverRouteRef(repo, method, name, file string) string {
	return repo + "\x00" + strings.ToUpper(method) + "\x00" + name + "\x00" + file
}

// baselineCallers finds, for each lost route, the baseline's client call sites whose
// matched_routes entry names it. The entry carries the target's repo, method, name and
// file, which is its full identity, so the count is exact. A baseline written before
// the entries existed yields none, and the finding then names no callers.
func baselineCallers(baseline *facts.Snapshot, lost []facts.Fact) map[string][]facts.Fact {
	want := make(map[string]bool, len(lost))
	for _, r := range lost {
		want[serverRouteRef(r.Repo, routeMethod(r), r.Name, r.File)] = true
	}
	out := map[string][]facts.Fact{}
	for _, f := range baseline.Facts {
		if f.Kind != facts.KindRoute || !isClientRoute(f) {
			continue
		}
		refs, _ := f.PropAny(facts.PropMatchedRoutes).([]any)
		seen := map[string]bool{}
		for _, r := range refs {
			entry, ok := r.(map[string]any)
			if !ok {
				continue
			}
			repo, _ := entry["repo"].(string)
			method, _ := entry["method"].(string)
			name, _ := entry["name"].(string)
			file, _ := entry["file"].(string)
			key := serverRouteRef(repo, method, name, file)
			if want[key] && !seen[key] {
				seen[key] = true
				out[key] = append(out[key], f)
			}
		}
	}
	for _, cs := range out {
		sort.Slice(cs, func(i, j int) bool {
			if cs[i].Repo != cs[j].Repo {
				return cs[i].Repo < cs[j].Repo
			}
			if cs[i].File != cs[j].File {
				return cs[i].File < cs[j].File
			}
			return cs[i].Line < cs[j].Line
		})
	}
	return out
}

func lostCallerInsight(route facts.Fact, callers []facts.Fact) facts.Insight {
	label := route.Name
	if m := routeMethod(route); m != "" {
		label = m + " " + route.Name
	}
	repo := route.Repo
	if repo == "" {
		repo = "(unlabeled)"
	}
	evidence := []facts.Evidence{route.EvidenceHere("server route no loaded client calls now")}
	evidence[0].Fact = route.Name
	before := "In the baseline a client call site matched it."
	if n := len(callers); n > 0 {
		before = fmt.Sprintf("In the baseline %d client call site(s) matched it.", n)
		for _, c := range callers {
			ev := c.EvidenceHere("client call site that matched it in the baseline")
			if caller, _ := c.PropAny(facts.PropCaller).(string); caller != "" {
				ev.Symbol = caller
			}
			ev.Fact = c.Name
			evidence = append(evidence, ev)
		}
	}
	return facts.Insight{
		Title:  fmt.Sprintf("%s%s in %s", LostCallerTitlePrefix, label, repo),
		Source: lostCallerSource,
		Description: fmt.Sprintf("%s in %s matches no client call site in any loaded repo now. %s "+
			"The snapshot cannot see consumers it does not contain (admin or ops scripts, cron jobs, webhooks, "+
			"third-party clients), so check those before removing the endpoint.", label, repo, before),
		Confidence: lostCallerConfidence,
		Evidence:   evidence,
		Actions: []string{
			"If the client call was removed on purpose, remove the endpoint or record why it stays",
			"If it was not, restore the client call or fix the path it calls",
		},
	}
}

// isLostCaller reports whether a finding is the per-route lost-caller finding,
// whose identity is its exact title and route file rather than the number-stripped
// title: two routes that differ only in a version segment are two findings.
func isLostCaller(in facts.Insight) bool {
	return in.Source == lostCallerSource && strings.HasPrefix(in.Title, LostCallerTitlePrefix)
}

func lostCallerKey(in facts.Insight) string {
	file := ""
	if len(in.Evidence) > 0 {
		file = in.Evidence[0].File
	}
	return in.Source + "\x00" + in.Title + "\x00" + file
}
