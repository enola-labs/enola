package facts

import "testing"

func TestSpellsSuperclass(t *testing.T) {
	for _, c := range []struct {
		written, target string
		want            bool
	}{
		{"Base", "Base", true},
		{"::Base", "Base", true},
		{"Base", "Shop::Base", true},
		{"V1::Base", "Shop::V1::Base", true},
		{"Base", "Shop::DataBase", false},
		{"Base", "Shop::Other", false},
		{"Base", "src/db.Base", true},
		{"Base", "src/db.DataBase", false},
		{"", "Base", false},
	} {
		if got := SpellsSuperclass(c.written, c.target); got != c.want {
			t.Errorf("SpellsSuperclass(%q, %q) = %v", c.written, c.target, got)
		}
	}
}
