package javaextractor

import (
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// A value taken from a map has the type the map is declared with.
func TestMapValuesHaveTheirType(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"src/main/java/app/Task.java": `package app;
public class Task { public void run() {} public Task next() { return this; } }
`,
		"src/main/java/app/Holder.java": `package app;
import java.util.*;
public class Holder { public Map<String, Task> tasks; public Map<String, Task> getTasks() { return tasks; } }
`,
		"src/main/java/app/Registry.java": `package app;
public class Registry { public Other get(String k) { return null; } }
class Other { void run() {} }
`,
		"src/main/java/app/Use.java": `package app;
import java.util.Map;
import java.util.concurrent.ConcurrentHashMap;
class Use {
  private final Map<String, Task> field = new ConcurrentHashMap<>();
  private Holder holder;
  private Registry registry;
  private Map<String, Task> own() { return field; }
  void get(Map<String, Task> m) { m.get("k").run(); }
  void getOrDefault(Map<String, ? extends Task> m) { m.getOrDefault("k", null).run(); }
  void local(Map<String, Task> m) { var t = m.get("k"); t.run(); }
  void values(Map<String, Task> m) { for (var t : m.values()) { t.run(); } }
  void typedEntry(Map<String, Task> m) { for (Map.Entry<String, Task> e : m.entrySet()) { e.getValue().run(); } }
  void inferredEntry(Map<String, Task> m) { for (var e : m.entrySet()) { e.getValue().run(); } }
  void ofField() { field.get("k").run(); }
  void ofThisField() { this.field.computeIfAbsent("k", k -> null).run(); }
  void ofOwnMethod() { own().get("k").run(); }
  void ofOtherField() { holder.tasks.get("k").run(); }
  void ofOtherMethod() { holder.getTasks().get("k").run(); }
  void valuesOfOther() { for (var t : holder.getTasks().values()) { t.run(); } }
  void entriesOfOther() { for (var e : holder.getTasks().entrySet()) { e.getValue().run(); } }
  void varOfOther() { var m = holder.tasks; m.get("k").run(); }
  void chain(Task t) { t.next().next().next().next().next().next().next().next().next().next().run(); }

  void key(Map<Task, String> m) { m.get(null).run(); }
  void raw(Map m) { m.get("k").run(); }
  void hides(Map<String, String> field) { field.get("k").run(); }
  void superWildcard(Map<String, ? super Task> m) { m.get("k").run(); }
  void otherGet() { registry.get("k").run(); }
}
`,
	})
	for _, name := range []string{
		"get", "getOrDefault", "local", "values", "typedEntry", "inferredEntry", "ofField", "ofThisField", "ofOwnMethod",
		"ofOtherField", "ofOtherMethod", "valuesOfOther", "entriesOfOther", "varOfOther", "chain",
	} {
		if !hasCall(ff, "src/main/java/app.Use."+name, "src/main/java/app.Task.run") {
			t.Errorf("%s: no call to Task.run", name)
		}
	}
	for _, name := range []string{"key", "raw", "hides", "superWildcard", "otherGet"} {
		if hasCall(ff, "src/main/java/app.Use."+name, "src/main/java/app.Task.run") {
			t.Errorf("%s: calls Task.run", name)
		}
	}
	if !hasCall(ff, "src/main/java/app.Use.otherGet", "src/main/java/app.Other.run") {
		t.Error("otherGet: no call to Other.run")
	}
}

func hasCall(ff []facts.Fact, from, to string) bool {
	for _, f := range ff {
		if f.Name == from && hasRelation(f, facts.RelCalls, to) {
			return true
		}
	}
	return false
}

// A chain on a library's receiver takes one step per call, not two.
func TestLongChainOnALibraryTypeIsLinear(t *testing.T) {
	chain := strings.Repeat(`.put("k", 1)`, 60)
	extractAll(t, map[string]string{"src/main/java/app/Use.java": `package app;
import org.json.JSONObject;
class Use { void run() { new JSONObject()` + chain + `; } }
`})
}
