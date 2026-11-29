package cppextractor

import (
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// Error recovery in a class body can run on over the declarations after the class.
// The body ends at its own brace; what follows belongs to the scope around it.
func TestDeclarationsAbsorbedByAClassBodyStayOutside(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"src/tag.h": `#include <stdint.h>
union tag {
	uint64_t u64;
	struct {
		FIELD(uint64_t reserved:28,
		FIELD(uint64_t V:1,
		;))
	} s;
};

enum event { EV_NOP = 0 };

int tag_lock(uint64_t addr);

int tag_unlock(uint64_t addr);

static inline int tag_wrapper(int a)
{
	return tag_lock(a);
}
`,
		"src/tag.c": `#include "tag.h"
int tag_lock(uint64_t addr) { return 0; }
int use(void) { return tag_unlock(1); }
`,
	})
	want := map[string]bool{"src.tag": true, "src.tag_unlock": true, "src.tag_lock": true, "src.event": true}
	for _, f := range ff {
		if f.Kind == facts.KindSymbol {
			delete(want, f.Name)
		}
	}
	if len(want) > 0 {
		for _, f := range ff {
			t.Log(f.Kind, f.Name)
		}
		t.Errorf("missing symbols: %v", want)
	}
}
