package scalaextractor

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// A class a META-INF/services file lists is loaded by name through the JDK
// ServiceLoader, and the file is its only reference. A nested class is written the
// class loader's way, `Outer$Inner`; a class this repository does not declare is left out.
func TestScalaClassesRegisteredInServiceFiles(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"core/src/main/scala/org/ex/Svc.scala": `package org.ex

trait Svc { def run(): Unit }

class Impl extends Svc { def run(): Unit = () }

class Unlisted

object Outer {
  class Inner extends Svc { def run(): Unit = () }
}
`,
		"core/src/main/resources/META-INF/services/org.ex.Svc": "# providers\norg.ex.Impl\norg.ex.Outer$Inner\norg.lib.Elsewhere\n",
	}
	var rel []string
	for name, src := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
		rel = append(rel, name)
	}
	slices.Sort(rel)
	ff, err := New().Extract(context.Background(), dir, rel)
	if err != nil {
		t.Fatal(err)
	}
	ref := fileRefFor(ff, "core/src/main/resources/META-INF/services/org.ex.Svc")
	if ref == nil {
		t.Fatal("no file reference for the service file")
	}
	var got []string
	for _, r := range ref.Relations {
		if r.Kind == facts.RelCalls {
			got = append(got, r.Target[strings.LastIndexByte(r.Target, '/')+1:])
		}
	}
	slices.Sort(got)
	if want := []string{"ex.Impl", "ex.Outer.Inner"}; !slices.Equal(got, want) {
		t.Errorf("registered %v, want %v", got, want)
	}
	if lang := ref.PropString("language"); lang != "scala" {
		t.Errorf("language %q, want scala", lang)
	}
}
