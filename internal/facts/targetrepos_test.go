package facts

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// placedTargets writes the store and returns, for each depends_on of the fact named
// from, the repository of the fact its target_id names, or "" without one, sorted.
func placedTargets(t *testing.T, s *Store, from string) ([]string, []byte) {
	t.Helper()
	var buf bytes.Buffer
	if err := s.WriteJSONL(&buf); err != nil {
		t.Fatal(err)
	}
	type line struct {
		ID        string `json:"id"`
		Name      string `json:"name"`
		Repo      string `json:"repo"`
		Relations []struct {
			Kind     string `json:"kind"`
			TargetID string `json:"target_id"`
		} `json:"relations"`
	}
	repoOf := map[string]string{}
	var src line
	for _, raw := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		var l line
		if err := json.Unmarshal([]byte(raw), &l); err != nil {
			t.Fatal(err)
		}
		repoOf[l.ID] = l.Repo
		if l.Name == from {
			src = l
		}
	}
	var out []string
	for _, r := range src.Relations {
		if r.Kind == RelDependsOn {
			out = append(out, repoOf[r.TargetID])
		}
	}
	slices.Sort(out)
	return out, buf.Bytes()
}

func contractFile(repo, path string) Fact {
	return Fact{Kind: KindFileRef, Repo: repo, Name: path, File: repo + "/" + path, RepoPrefixed: true}
}

// Two repositories holding a contract at one path: the workflow's two relations name
// the same path, and target_repos says which repository each lands in. Each gets its
// own id, whichever order target_repos lists them in, and a third repository holding the
// same path takes neither.
func TestTargetReposPlaceRelationsInTheirRepositories(t *testing.T) {
	const path = "src/shared/contract.yaml"
	build := func(order ...string) *Store {
		s := NewStore()
		flow := Fact{Kind: KindFileRef, Repo: "caller", Name: "src/flow/contract.yaml", File: "caller/src/flow/contract.yaml", RepoPrefixed: true,
			Relations: []Relation{{Kind: RelDependsOn, Target: path}, {Kind: RelDependsOn, Target: path}},
			Props: map[string]any{PropTargetRepos: []map[string]any{
				{"kind": RelDependsOn, "target": path, "repo": order[0]},
				{"kind": RelDependsOn, "target": path, "repo": order[1]},
			}}}
		s.Add(flow, contractFile("shelf", path), contractFile("studio", path), contractFile("unrelated", path))
		return s
	}
	want := []string{"shelf", "studio"}
	got, first := placedTargets(t, build("shelf", "studio"), "src/flow/contract.yaml")
	if !slices.Equal(got, want) {
		t.Fatalf("relations land in %v, want %v", got, want)
	}
	if got, _ = placedTargets(t, build("studio", "shelf"), "src/flow/contract.yaml"); !slices.Equal(got, want) {
		t.Fatalf("reversed: relations land in %v, want %v", got, want)
	}

	// Read back, the prop is decoded JSON and the ids come out the same.
	restored := NewStore()
	if err := restored.ReadJSONL(bytes.NewReader(first)); err != nil {
		t.Fatal(err)
	}
	if _, again := placedTargets(t, restored, "src/flow/contract.yaml"); !bytes.Equal(first, again) {
		t.Fatal("a restored store wrote different facts")
	}
}

// A relation target_repos places in a repository resolves there or nowhere: never on
// a fact of that name in the caller's own repository or a third one.
func TestTargetReposNeverFallBackByName(t *testing.T) {
	const path = "src/shared/contract.yaml"
	s := NewStore()
	flow := Fact{Kind: KindFileRef, Repo: "caller", Name: "src/flow/contract.yaml", File: "caller/src/flow/contract.yaml", RepoPrefixed: true,
		Relations: []Relation{{Kind: RelDependsOn, Target: path}},
		Props:     map[string]any{PropTargetRepos: []map[string]any{{"kind": RelDependsOn, "target": path, "repo": "gone"}}}}
	s.Add(flow, contractFile("caller", path), contractFile("shelf", path))
	if got, _ := placedTargets(t, s, "src/flow/contract.yaml"); !slices.Equal(got, []string{""}) {
		t.Fatalf("a relation placed in a repository without the file landed in %v", got)
	}
}
