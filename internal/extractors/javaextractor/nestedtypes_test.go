package javaextractor

import (
	"slices"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

func TestNestedTypeByItsSimpleName(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"src/app/Outer.java": `package app;
import lib.Remote;
public class Outer extends Base {
  private Parser field;
  int viaNew() { return new Parser().parse(); }
  int viaLocal() { Parser p = new Parser(); return p.parse(); }
  int viaField() { return field.parse(); }
  int viaStatic() { return Parser.make(); }
  int qualified() { Outer.Parser p = new Outer.Parser(); return p.parse(); }
  int inherited() { return new Shared().share(); }
  int sibling() { return new Plain().plain(); }
  int remote() { return new Remote.Part().part(); }
  int inBody() { class Local { int go() { return 1; } } return new Local().go(); }
  static class Parser { int parse() { return 1; } static int make() { return 2; } Parser again() { return new Parser(); } }
  static class Child extends Parent { }
  static class Parent { }
}
`,
		"src/app/Parser.java": `package app;
public class Parser { int parse() { return 0; } }
`,
		"src/app/Shared.java": `package app;
public class Shared { int share() { return 0; } }
`,
		"src/app/Base.java": `package app;
public class Base { protected static class Shared { int share() { return 1; } } }
`,
		"src/app/Plain.java": `package app;
public class Plain { int plain() { return new Parser().parse(); } }
`,
		"src/lib/Remote.java": `package lib;
public class Remote { public static class Part { public int part() { return 1; } } }
`,
	})
	for name, want := range map[string]string{
		"Outer.viaNew": "src/app.Outer.Parser.parse", "Outer.viaLocal": "src/app.Outer.Parser.parse",
		"Outer.viaField": "src/app.Outer.Parser.parse", "Outer.viaStatic": "src/app.Outer.Parser.make",
		"Outer.qualified": "src/app.Outer.Parser.parse", "Outer.inherited": "src/app.Base.Shared.share",
		"Outer.sibling": "src/app.Plain.plain", "Outer.remote": "src/lib.Remote.Part.part",
		"Outer.inBody": "src/app.Outer.Local.go", "Plain.plain": "src/app.Parser.parse",
	} {
		if f := javaSym(t, ff, name); !slices.Equal(javaCallTargets(f), []string{want}) {
			t.Errorf("%s calls %v, want only %s", name, javaCallTargets(f), want)
		}
	}
	for name, want := range map[string]string{
		"Outer.viaNew": "src/app.Outer.Parser", "Outer.qualified": "src/app.Outer.Parser",
		"Outer.Parser.again": "src/app.Outer.Parser", "Outer.inherited": "src/app.Base.Shared",
	} {
		if f := javaSym(t, ff, name); !f.HasRelation(facts.RelInstantiates, want) {
			t.Errorf("%s must instantiate %s: %v", name, want, f.Relations)
		}
	}
	if f := javaSym(t, ff, "Outer.Child"); !f.HasRelation(facts.RelImplements, "src/app.Outer.Parent") {
		t.Errorf("Child must extend the nested Parent: %v", f.Relations)
	}
}
