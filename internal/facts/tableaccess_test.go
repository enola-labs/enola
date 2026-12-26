package facts

import (
	"slices"
	"testing"
)

func TestAddTableAccessKeepsEachListSortedAndDistinct(t *testing.T) {
	var f Fact
	AddTableAccess(&f, "orders", true, true)
	AddTableAccess(&f, "audit", false, true)
	AddTableAccess(&f, "orders", false, true)
	AddTableAccess(&f, "users", false, false)
	if got, _ := f.PropAny(PropReadsTables).([]string); !slices.Equal(got, []string{"orders"}) {
		t.Errorf("reads = %v", got)
	}
	if got, _ := f.PropAny(PropWritesTables).([]string); !slices.Equal(got, []string{"audit", "orders"}) {
		t.Errorf("writes = %v", got)
	}
	if !PropMatches(f.PropAny(PropWritesTables), "", "orders") || PropMatches(f.PropAny(PropWritesTables), "", "order") {
		t.Error("a table is matched by its whole name")
	}
}
