package server_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A name declared in more files than governing_intent renders must say how many it
// left out: five sections alone read as "five files match".
func TestGoverningIntent_DisclosesSitesBeyondTheCap(t *testing.T) {
	eng, cfg := newTestEngine(t)
	s := connect(t, eng, cfg)

	repo := filepath.Join(t.TempDir(), "svc")
	files := map[string]string{
		"package.json": `{"name":"svc","dependencies":{"express":"^4.18.0"}}` + "\n",
		"docs/decision.md": "---\nenola_intent:\n  page:\n    type: decision\n    status: living\n" +
			"    anchors:\n      - {repo: svc, path: src}\n---\nbody\n",
	}
	for i := 1; i <= 7; i++ {
		files[fmt.Sprintf("src/r%d.js", i)] = "const express = require('express');\nconst app = express();\n" +
			"app.get('/health', (req, res) => res.send('ok'));\nmodule.exports = app;\n"
	}
	for path, body := range files {
		full := filepath.Join(repo, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if res := s.call(t, "generate_snapshot", map[string]any{"repo_path": repo, "fresh": true}); res.IsError {
		t.Fatalf("generate_snapshot: %s", text(res))
	}

	out := text(s.call(t, "governing_intent", map[string]any{"target": "/health"}))
	if n := strings.Count(out, "### src/r"); n != 5 {
		t.Fatalf("want five rendered sites, got %d:\n%s", n, out)
	}
	if !strings.Contains(out, "7 files match") || !strings.Contains(out, "src/r6.js (svc)") || !strings.Contains(out, "src/r7.js (svc)") {
		t.Errorf("the answer must count the seven sites and name the two it did not render:\n%s", out)
	}

	out = text(s.call(t, "governing_intent", map[string]any{"target": "src/r1.js"}))
	if strings.Contains(out, "files match") {
		t.Errorf("one site needs no count:\n%s", out)
	}
}
