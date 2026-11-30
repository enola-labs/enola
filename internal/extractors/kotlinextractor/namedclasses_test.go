package kotlinextractor

import (
	"slices"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

func TestKotlinClassesRegisteredOrNamedByQualifiedName(t *testing.T) {
	ff := extractKotlinRepo(t, map[string]string{
		"app/src/main/kotlin/com/acme/Parts.kt": `package com.acme

class Auto
class Listed
class Provider
class Outer { class Inner }
class Screen
class Conditioned
class Logged
class Joined
class Self { val name = "com.acme.Self" }
class Tested
class Templated { class Inner }
`,
		"app/src/main/kotlin/com/acme/Loader.kt": `package com.acme

private const val SCREEN = "com.acme.Screen"

@ConditionalOnClass(name = ["com.acme.Conditioned"])
class Loader {
    private val log = LoggerFactory.getLogger("com.acme.Logged")

    fun load(): Class<*> = Class.forName("com.acme.Outer\$Inner")

    fun other(s: String) = "com.acme.Joined" + s

    fun template(Inner: String) = Class.forName("com.acme.Templated.$Inner")
}
`,
		"app/src/test/kotlin/com/acme/LoaderTest.kt": `package com.acme

class LoaderTest { fun t() = Class.forName("com.acme.Tested") }
`,
		"app/src/main/resources/META-INF/spring.factories":                          "a.b.Key=\\\ncom.acme.Auto,\\\n  com.lib.Other\n",
		"app/src/main/resources/META-INF/spring/org.boot.AutoConfiguration.imports": "# c\ncom.acme.Listed\n",
		"app/src/main/resources/META-INF/services/com.lib.Spi":                      "com.acme.Provider\ncom.acme.Outer$Inner\n",
		"app/src/test/resources/META-INF/spring/org.boot.AutoConfiguration.imports": "com.acme.Tested\n",
	})
	var refs, names []string
	for _, f := range ff {
		for _, r := range f.Relations {
			switch {
			case f.Kind == facts.KindFileRef && r.Kind == facts.RelCalls:
				refs = append(refs, r.Target[strings.LastIndexByte(r.Target, '/')+1:])
			case f.Kind == facts.KindSymbol && r.Kind == facts.RelNames:
				names = append(names, f.Name[strings.LastIndexByte(f.Name, '/')+1:]+" "+r.Target[strings.LastIndexByte(r.Target, '/')+1:])
			}
		}
		if _, kept := f.Prop(propNamedClasses); kept {
			t.Errorf("%s: named_classes leaked into the facts", f.Name)
		}
	}
	slices.Sort(refs)
	slices.Sort(names)
	if want := []string{"acme.Auto", "acme.Listed", "acme.Outer.Inner", "acme.Provider"}; !slices.Equal(refs, want) {
		t.Errorf("registered %v, want %v", refs, want)
	}
	if want := []string{"acme.Loader.load acme.Outer.Inner", "acme.SCREEN acme.Screen"}; !slices.Equal(names, want) {
		t.Errorf("named %v, want %v", names, want)
	}
}
