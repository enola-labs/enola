package kafkatopics

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPropertiesResolve(t *testing.T) {
	repo := t.TempDir()
	files := map[string]string{
		"svc/src/main/resources/application.yml": "orders:\n  topic: orders.v1\n  env: ${ORDERS_TOPIC:from-env}\n  both: here\n  loop: ${orders.loop}\n  list: [a, b]\n" +
			"---\nspring.config.activate.on-profile: dev\norders:\n  topic: orders.v1\n  split: dev\n",
		"svc/src/main/resources/application-prod.properties": "orders.both = there\norders.split=prod\norders.prod: only-prod\n",
		"svc/src/test/resources/application.yml":             "orders:\n  topic: from-test\n",
		"other/src/main/resources/application.yml":           "orders:\n  elsewhere: x\n",
		"svc/src/main/resources/broken/application.yaml":     "a: [\n",
	}
	var names []string
	for name, src := range files {
		path := filepath.Join(repo, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	p := NewProperties(repo, names)
	for _, c := range []struct{ text, want, from string }{
		{"${orders.topic}", "orders.v1", "property"},
		{"acme.${orders.topic}.dlq", "acme.orders.v1.dlq", "property"},
		{"${orders.topic:unused}", "orders.v1", "property"},
		{"${orders.env}", "from-env", "property_default"},
		{"${orders.list[1]}", "b", "property"},
		{"${orders.prod}", "only-prod", "property"},
		{"${missing:fallback}", "fallback", "property_default"},
		{"${missing:${orders.topic}}", "orders.v1", "property_default"},
		{"${missing}", "", ""},
		{"${orders.both}", "", ""},      // a profile gives it another value
		{"${orders.split}", "", ""},     // two profiles disagree
		{"${orders.elsewhere}", "", ""}, // another module's
		{"${orders.loop}", "", ""},
		{"${orders.topic", "", ""},
	} {
		got, from, ok := p.Resolve(c.text, "svc/src/main/java/app/A.java")
		if got != c.want || ok != (c.want != "") || ok && from != c.from {
			t.Errorf("Resolve(%q) = %q, %q, %v; want %q, %q", c.text, got, from, ok, c.want, c.from)
		}
	}
	if got, _, ok := p.Resolve("${orders.topic}", "tools/A.java"); ok {
		t.Errorf("a file of no module resolves to %q", got)
	}
}
