package perf

import (
	"slices"
	"strings"
	"testing"
)

func TestBatchForms(t *testing.T) {
	for _, tc := range []struct {
		method string
		want   string
	}{
		{"findById", "findByIds"},
		{"getResponseSchedule", "getResponseSchedules"},
		{"findUserById", "findUsersByIds"},
		{"get_user", "get_users"},
		{"get_user_by_id", "get_users_by_ids"},
		{"findUser", "findManyUser"},
		{"getCategory", "getCategories"},
		{"getStatus", "getStatuses"},
		{"loadByID", "loadByIDs"},
	} {
		if got := batchForms(tc.method); !slices.Contains(got, tc.want) {
			t.Errorf("batchForms(%q) = %v, want it to hold %q", tc.method, got, tc.want)
		}
	}
}

// A call in a loop whose batch version is declared beside it names that version and
// sorts ahead of a finding with no batch version. Its severity is what it was: a
// plural read off a name can be a query or a page (`getRuleChains(pageLink)`), not a
// batch, so the hint orders and words, and never raises.
func TestCallInLoop_BatchSiblingIsNamedAndFirst(t *testing.T) {
	store := ioStore(map[string][]string{
		"src/repo.Users.findById":  {"net"},
		"src/repo.Users.findByIds": {"net"},
		"src/repo.Mail.send":       {"db"},
	}, "src/repo.Users.findById")
	got := Analyze(store)
	f, ok := findFinding(got, "src/svc.run", "call-in-loop")
	if !ok {
		t.Fatalf("no call-in-loop on run; got %+v", got)
	}
	if f.Severity != "medium" {
		t.Errorf("severity %s, want medium: a network-only call stays medium with a hint", f.Severity)
	}
	if len(f.BatchWith) != 1 || f.BatchWith[0] != "src/repo.Users.findById -> src/repo.Users.findByIds" {
		t.Errorf("batch_with %v", f.BatchWith)
	}
	if !strings.Contains(f.Why, "findByIds is declared beside findById") {
		t.Errorf("why %q does not name the batch version", f.Why)
	}

	other := Finding{Symbol: "a", Kind: "call-in-loop", Severity: "medium", RiskScore: 5}
	fs := []Finding{other, f}
	sortFindings(fs)
	if fs[0].Symbol != "src/svc.run" {
		t.Errorf("the finding with a batch version is not first: %v", []string{fs[0].Symbol, fs[1].Symbol})
	}
}

// A batch function that loops over its own single-item version is the finding,
// not its fix: it is not named as its own batch version.
func TestCallInLoop_BatchSiblingIsNotTheCaller(t *testing.T) {
	if got := batchSibling("src/repo.Flags.findByTeamId", "src/repo.Flags.findByTeamIds",
		map[string]funcInfo{"src/repo.Flags.findByTeamIds": {}}); got != "" {
		t.Errorf("batchSibling named the caller: %q", got)
	}
	if got := batchSibling("src/repo.Flags.findByTeamId", "src/svc.run",
		map[string]funcInfo{"src/other.Flags.findByTeamIds": {}}); got != "" {
		t.Errorf("batchSibling named a function in another class: %q", got)
	}
}

// A plural that calls the single-item version in its own loop is the same calls one
// by one, and is not offered as a batch.
func TestCallInLoop_BatchSiblingIsNotALoopOverTheCallee(t *testing.T) {
	byName := map[string]funcInfo{
		"src/convert.ToUsers": {CallsInLoop: []string{"src/convert.ToUser"}},
	}
	if got := batchSibling("src/convert.ToUser", "src/svc.run", byName); got != "" {
		t.Errorf("batchSibling offered a loop over the callee: %q", got)
	}
}
