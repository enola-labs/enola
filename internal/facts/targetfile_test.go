package facts

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestWriteJSONLTargetIDNamesTheTargetFileEndpoint(t *testing.T) {
	s := NewStore()
	s.Add(
		Fact{Kind: KindFileRef, Name: "src/b.ts", File: "src/b.ts"},
		Fact{Kind: KindDependency, Name: "src -> src/b", File: "src/a.ts", Relations: []Relation{{Kind: RelImports, Target: "src/b", TargetFile: "src/b.ts"}}},
		Fact{Kind: KindDependency, Name: "src -> src/x", File: "src/a.ts", Relations: []Relation{{Kind: RelImports, Target: "src/x", TargetFile: "src/gone.ts"}}},
	)
	var buf bytes.Buffer
	if err := s.WriteJSONL(&buf); err != nil {
		t.Fatal(err)
	}
	ids := map[string]string{}
	var endpoint string
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		var raw map[string]any
		if err := json.Unmarshal([]byte(line), &raw); err != nil {
			t.Fatal(err)
		}
		if raw["kind"] == KindFileRef {
			endpoint, _ = raw["id"].(string)
		}
		rels, _ := raw["relations"].([]any)
		for _, r := range rels {
			id, _ := r.(map[string]any)["target_id"].(string)
			ids[raw["name"].(string)] = id
		}
	}
	if endpoint == "" || ids["src -> src/b"] != endpoint {
		t.Errorf("target_id = %q, want the file_ref's id %q", ids["src -> src/b"], endpoint)
	}
	if ids["src -> src/x"] != "" {
		t.Errorf("an unresolvable TargetFile still gave target_id %q", ids["src -> src/x"])
	}
}
