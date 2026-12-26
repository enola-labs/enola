package rubyextractor

import (
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// `f(styles:)` passes what `styles` returns, unless a local of the name exists.
func TestOmittedHashValue_IsACall(t *testing.T) {
	got := symbolsByName(extractConstRepo(t, map[string]string{"lib/image.rb": `class Image
  def styles; end
  def size; end
  def width; end
  def name; end
  def build(width)
    name = "x"
    show(1, styles:, width:, name:)
    {size:, depth: 3}
  end
  def written; show(size: 1); end
end
`}))
	build, written := got["Image#build"], got["Image#written"]
	for name, want := range map[string]bool{"styles": true, "size": true, "width": false, "name": false} {
		if has := build.HasRelation(facts.RelCalls, "Image#"+name); has != want {
			t.Errorf("build calls %s: %v, want %v", name, has, want)
		}
	}
	if written.HasRelation(facts.RelCalls, "Image#size") {
		t.Error("a key with a value is no call")
	}
}
