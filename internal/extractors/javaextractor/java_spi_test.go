package javaextractor

import (
	"slices"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// TestJavaSPIServiceFileRefs: a Dubbo/JDK SPI service file registers an impl class
// by fully-qualified name; the extractor must fold that registration in as a
// KindFileRef reference so the impl (loaded by name via ExtensionLoader/ServiceLoader,
// never called in code) is not reported as a dead-code orphan. An entry that does not
// resolve to an in-repo type (e.g. java.lang.String) yields no reference.
func TestJavaSPIServiceFileRefs(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"src/main/java/com/example/spi/RandomBalance.java": `package com.example.spi;
public class RandomBalance implements LoadBalance {}
`,
		"src/main/resources/META-INF/dubbo/internal/com.example.spi.LoadBalance": `# leading comment
random=com.example.spi.RandomBalance

builtin=java.lang.String
`,
	})

	const impl = "src/main/java/com/example/spi.RandomBalance"
	refs := factsByKind(ff, facts.KindFileRef)
	if len(refs) == 0 {
		t.Fatal("no KindFileRef facts emitted for the SPI service file")
	}
	found := false
	for _, r := range refs {
		if hasRelation(r, facts.RelCalls, impl) {
			found = true
		}
		if hasRelation(r, facts.RelCalls, "java.lang.String") {
			t.Error("external SPI entry java.lang.String must not be folded as a reference")
		}
	}
	if !found {
		t.Errorf("SPI impl %s has no KindFileRef RelCalls reference; it would be a false orphan", impl)
	}
}

// Spring instantiates the classes its factory and imports files list.
func TestJavaSpringRegistrationFileRefs(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"src/main/java/com/example/A.java":      "package com.example;\npublic class A { public static class Nested {} }\n",
		"src/main/java/com/example/B.java":      "package com.example;\npublic class B {}\n",
		"src/main/java/com/example/C.java":      "package com.example;\npublic class C {}\n",
		"src/main/java/com/example/Tested.java": "package com.example;\npublic class Tested {}\n",
		"src/main/java/com/example/Key.java":    "package com.example;\npublic interface Key {}\n",
		"src/main/resources/META-INF/spring.factories": "# c\ncom.example.Key=\\\ncom.example.A$Nested,\\\n  com.example.B\n" +
			"org.boot.Other=org.boot.Impl\n",
		"src/main/resources/META-INF/spring/org.boot.AutoConfiguration.imports": "com.example.C # t\n",
		"src/test/resources/META-INF/spring.factories":                          "org.boot.Other=com.example.Tested\n",
	})
	var got []string
	for _, r := range factsByKind(ff, facts.KindFileRef) {
		for _, rel := range r.Relations {
			got = append(got, rel.Target)
		}
	}
	slices.Sort(got)
	const dir = "src/main/java/com/example."
	if want := []string{dir + "A.Nested", dir + "B", dir + "C"}; !slices.Equal(got, want) {
		t.Errorf("registered %v, want %v", got, want)
	}
}

// A string that is exactly a declared class's qualified name loads the class.
func TestJavaStringNamesAClass(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"src/main/java/com/example/Parts.java": `package com.example;
class Loaded { static class Nested {} }
class Constant {}
class Listed {}
class Conditioned {}
class Logged {}
class Joined {}
class Compared {}
class Tested {}
`,
		"src/main/java/com/example/Loader.java": `package com.example;
@ConditionalOnClass(name = "com.example.Conditioned")
public class Loader {
    static final String NAME = "com.example.Constant";
    static final String SELF = "com.example.Loader";
    private final Logger log = LoggerFactory.getLogger("com.example.Logged");
    @Activate(onClass = "com.example.Conditioned")
    int field;
    Class<?> load() throws Exception { return Class.forName("com.example.Loaded$Nested"); }
    void all(String s) {
        use("com.example.Joined." + s, "com.example.Joined" + s, "see com.example.Joined", "com.example.Joined.run");
        List.of("com.example.Listed").forEach(x -> use(x));
        if (s != null && "com.example.Compared".equals(s)) { use(s); }
    }
}
`,
		"src/test/java/com/example/LoaderTest.java": `package com.example;
class LoaderTest { void t() throws Exception { Class.forName("com.example.Tested"); } }
`,
	})
	var got []string
	for _, f := range factsByKind(ff, facts.KindSymbol) {
		for _, r := range f.Relations {
			if r.Kind == facts.RelNames {
				got = append(got, strings.TrimPrefix(r.Target, "src/main/java/com/example."))
			}
		}
	}
	slices.Sort(got)
	if want := []string{"Compared", "Constant", "Listed", "Loaded.Nested"}; !slices.Equal(got, want) {
		t.Errorf("named %v, want %v", got, want)
	}
}

// TestJavaRuleNodeProp: a class annotated @RuleNode (a ThingsBoard rule-engine node,
// discovered at runtime by classpath scanning, with no in-code caller) must carry
// scanned_plugin=true so the orphan detector treats it as a framework entry point.
func TestJavaRuleNodeProp(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"src/main/java/com/example/rules/MyNode.java": `package com.example.rules;
@RuleNode(type = ComponentType.ACTION, name = "My Node")
public class MyNode implements TbNode {}
`,
		// A plain class carrying no scanned-plugin annotation must NOT get the prop.
		"src/main/java/com/example/rules/Plain.java": `package com.example.rules;
public class Plain {}
`,
	})

	node, ok := findFactKind(ff, facts.KindSymbol, "src/main/java/com/example/rules.MyNode")
	if !ok {
		t.Fatal("MyNode symbol fact not found")
	}
	if node.Props["scanned_plugin"] != true {
		t.Errorf("MyNode scanned_plugin = %v, want true", node.Props["scanned_plugin"])
	}
	plain, ok := findFactKind(ff, facts.KindSymbol, "src/main/java/com/example/rules.Plain")
	if !ok {
		t.Fatal("Plain symbol fact not found")
	}
	if plain.Props["scanned_plugin"] != nil {
		t.Errorf("Plain scanned_plugin = %v, want nil (no over-tagging)", plain.Props["scanned_plugin"])
	}
}
