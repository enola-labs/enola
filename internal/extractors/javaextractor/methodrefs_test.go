package javaextractor

import (
	"slices"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// A method handed on as a value is used by the declaration it is written in: on
// this, on a field, on a type, inherited, and through super.
func TestJavaMethodReferenceIsACall(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"src/main/java/com/acme/Base.java": `package com.acme;

public abstract class Base {
    protected void inherited(String s) {}
    protected void shadowed(String s) {}
}
`,
		"src/main/java/com/acme/Store.java": `package com.acme;

public class Store {
    public void save(String s) {}
    public static String parse(String s) { return s; }
}
`,
		"src/main/java/com/acme/Item.java": `package com.acme;

public class Item {
    public Item(String s) {}
}
`,
		"src/main/java/com/acme/Worker.java": `package com.acme;

import java.util.List;
import java.util.function.Consumer;

public class Worker extends Base {
    private final Store store = new Store();
    private Consumer<String> handler;

    public void init(List<String> xs) {
        this.handler = this::process;
        xs.forEach(store::save);
        xs.stream().map(Store::parse).map(Item::new).forEach(this::inherited);
        xs.forEach(super::shadowed);
        xs.forEach(System.out::println);
        Store[] none = xs.stream().map(Store::parse).toArray(Store[]::new);
    }

    private void process(String s) {}

    @Override
    protected void shadowed(String s) {}
}
`,
	})
	init := javaSym(t, ff, "Worker.init")
	calls := javaCallTargets(init)
	for _, want := range []string{
		"src/main/java/com/acme.Worker.process",
		"src/main/java/com/acme.Store.save",
		"src/main/java/com/acme.Store.parse",
		"src/main/java/com/acme.Base.inherited",
		"src/main/java/com/acme.Base.shadowed",
	} {
		if !slices.Contains(calls, want) {
			t.Errorf("init calls %v, want %s", calls, want)
		}
	}
	if slices.Contains(calls, "src/main/java/com/acme.Worker.shadowed") {
		t.Errorf("super::shadowed resolved to the override: %v", calls)
	}
	if !init.HasRelation(facts.RelInstantiates, "src/main/java/com/acme.Item") {
		t.Errorf("Item::new is no instantiation: %v", init.Relations)
	}
	if slices.Contains(init.PropStrings(facts.PropInheritedCalls), "src/main/java/com/acme.Worker.shadowed") {
		t.Errorf("super::shadowed is spelled through the subtype, which sends it back to the override")
	}
	if init.HasRelation(facts.RelInstantiates, "src/main/java/com/acme.Store") {
		t.Errorf("Store[]::new instantiates Store: %v", init.Relations)
	}
	if javaIO(init) {
		t.Errorf("a reference to a library member made init perform I/O")
	}
}

// `super.start()` in an override is a call to the method the override replaces, not
// to itself and not to nothing.
func TestJavaSuperCallIsACallAboveTheOverride(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"src/main/java/com/acme/Base.java": `package com.acme;

public abstract class Base {
    protected void start() {}
}
`,
		"src/main/java/com/acme/Mid.java": `package com.acme;

public abstract class Mid extends Base {
}
`,
		"src/main/java/com/acme/Core.java": `package com.acme;

public class Core extends Mid {
    @Override
    protected void start() {
        super.start();
        more();
    }

    private void more() {}
}
`,
	})
	start := javaSym(t, ff, "Core.start")
	calls := javaCallTargets(start)
	if !slices.Contains(calls, "src/main/java/com/acme.Base.start") {
		t.Errorf("Core.start calls %v, want Base.start", calls)
	}
	if slices.Contains(calls, "src/main/java/com/acme.Core.start") {
		t.Errorf("super.start() resolved to the override itself: %v", calls)
	}
	if slices.Contains(start.PropStrings(facts.PropInheritedCalls), "src/main/java/com/acme.Core.start") {
		t.Errorf("super.start() is spelled through the subtype")
	}
}
