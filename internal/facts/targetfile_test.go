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
		Fact{Kind: KindDependency, Name: "src -> src/b", File: "src/a.ts", Props: map[string]any{PropImportFile: "src/b.ts"}, Relations: []Relation{{Kind: RelImports, Target: "src/b"}}},
		Fact{Kind: KindDependency, Name: "src -> src/x", File: "src/a.ts", Props: map[string]any{PropImportFile: "src/gone.ts"}, Relations: []Relation{{Kind: RelImports, Target: "src/x"}}},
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

// Includes of two headers in one directory have one relation between them, name for
// name. Each keeps its own file, through the frozen store's shared relations and
// through a read of what was written.
func TestWriteJSONLKeepsTheFileOfImportsThatShareATarget(t *testing.T) {
	s := NewStore()
	for _, h := range []string{"a.h", "b.h", "c.h"} {
		s.Add(
			Fact{Kind: KindFileRef, Name: "inc/" + h, File: "inc/" + h},
			Fact{Kind: KindDependency, Name: "src -> " + h, File: "src/m.c", Props: map[string]any{PropImportFile: "inc/" + h},
				Relations: []Relation{{Kind: RelImports, Target: "inc"}}},
		)
	}
	s.Freeze()
	for _, round := range []string{"written", "read back"} {
		var buf bytes.Buffer
		if err := s.WriteJSONL(&buf); err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
			var raw struct {
				Kind, Name string
				Relations  []struct {
					TargetFile string `json:"target_file"`
					TargetID   string `json:"target_id"`
				}
			}
			if err := json.Unmarshal([]byte(line), &raw); err != nil {
				t.Fatal(err)
			}
			if raw.Kind != KindDependency {
				continue
			}
			want := "inc/" + strings.TrimPrefix(raw.Name, "src -> ")
			if got := raw.Relations[0]; got.TargetFile != want || got.TargetID == "" {
				t.Errorf("%s: %s lands on %q (id %q), want %s", round, raw.Name, got.TargetFile, got.TargetID, want)
			}
		}
		s = NewStore()
		if err := s.ReadJSONL(&buf); err != nil {
			t.Fatal(err)
		}
	}
}
