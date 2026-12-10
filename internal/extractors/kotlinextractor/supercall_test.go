package kotlinextractor

import (
	"slices"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// `super.start()` in an override is a call to the method the override replaces, not
// to itself and not to nothing.
func TestKotlinSuperCallIsACallAboveTheOverride(t *testing.T) {
	ff := extractKotlinRepo(t, map[string]string{
		"src/main/kotlin/app/queue/Base.kt": `package app.queue

abstract class Base {
    open fun start() {}
}

abstract class Mid : Base()
`,
		"src/main/kotlin/app/queue/Core.kt": `package app.queue

class Core : Mid() {
    override fun start() {
        super.start()
        more()
    }

    private fun more() {}
}
`,
	})
	var start facts.Fact
	for _, f := range ff {
		if f.Kind == facts.KindSymbol && f.Name == "src/main/kotlin/app/queue.Core.start" {
			start = f
		}
	}
	if start.Name == "" {
		t.Fatal("no Core.start")
	}
	var calls []string
	for _, r := range start.Relations {
		if r.Kind == facts.RelCalls {
			calls = append(calls, r.Target)
		}
	}
	if !slices.Contains(calls, "src/main/kotlin/app/queue.Base.start") {
		t.Errorf("Core.start calls %v, want Base.start", calls)
	}
	if slices.Contains(calls, "src/main/kotlin/app/queue.Core.start") {
		t.Errorf("super.start() resolved to the override itself: %v", calls)
	}
	if slices.Contains(start.PropStrings(facts.PropInheritedCalls), "src/main/kotlin/app/queue.Core.start") {
		t.Errorf("super.start() is spelled through the subtype")
	}
}
