package rubyextractor

import (
	"slices"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// A class answers a call with the methods of the modules it extends, after its own and
// before those of its superclass.
func TestExtendedModule_AnswersClassMethodCalls(t *testing.T) {
	all := extractConstRepo(t, map[string]string{
		"lib/tools.rb": `module Shop
  module Base
    def deep; end
  end
  module Tools
    include Base
    def make(x); end
    def own; end
    def parents; end
  end
  module Late
    def make(x); end
  end
  module Solo
    extend self
    def up(x); end
    def self.via; up(1); end
  end
  module Track
    module ClassMethods
      def track; end
    end
  end
end
`,
		"lib/user.rb": `module Shop
  class Parent
    def self.parents; end
    def self.high; end
  end
  class Direct < Parent
    extend Tools
    def self.own; end
    def self.inside; make(1); end
    def instance; make(1); end
  end
  class Child < Direct
  end
  class Two
    extend Tools
    extend Late
  end
  class Open
    extend Tools
    extend Vendor::Thing
    class << self
      include Late
    end
  end
  class Tracked
    include Track
  end
  class Only
    include Tools
  end
end
`,
		"spec/support/stub.rb": `module Stub
  def push(x); end
end
module Bus
  extend Stub
end
class Checker
  def go; Bus.push(1); end
end
`,
		"app/bus_user.rb": `class BusUser
  def go; Bus.push(1); end
end
`,
		"app/solo_user.rb": `class SoloUser
  def go; Shop::Solo.up(1); end
end
`,
		"lib/caller.rb": `module Shop
  class Caller
    def direct; Direct.make(1); end
    def deep; Direct.deep; end
    def own; Direct.own; end
    def parents; Direct.parents; end
    def high; Direct.high; end
    def child; Child.make(1); end
    def two; Two.make(1); end
    def open; Open.own; end
    def eigen; Open.make(1); end
    def solo; Solo.up(1); end
    def tracked; Tracked.track; end
    def included; Only.make(1); end
    def missing; Direct.nothing; end
  end
end
`,
	})
	got := symbolsByName(all)
	if !slices.ContainsFunc(all, func(f facts.Fact) bool {
		return f.Kind == facts.KindDependency && f.Name == "app -> lib" && f.HasRelation(facts.RelImports, "lib")
	}) {
		t.Error("app no longer imports lib, whose module it calls")
	}
	for caller, want := range map[string]string{
		"Shop::Caller#direct":   "Shop::Tools#make",
		"Shop::Caller#deep":     "Shop::Base#deep",
		"Shop::Caller#own":      "Shop::Direct.own",
		"Shop::Caller#parents":  "Shop::Tools#parents",
		"Shop::Caller#high":     "Shop::Parent.high",
		"Shop::Caller#child":    "Shop::Tools#make",
		"Shop::Caller#two":      "Shop::Late#make",
		"Shop::Caller#open":     "Shop::Tools#own", // the module from outside is stepped over
		"Shop::Caller#eigen":    "Shop::Late#make",
		"Shop::Caller#solo":     "Shop::Solo#up",
		"Shop::Caller#tracked":  "Shop::Track::ClassMethods#track",
		"Shop::Caller#included": "Shop::Only.make", // include gives instance methods only
		"Shop::Caller#missing":  "Shop::Direct.nothing",
		"Shop::Direct.inside":   "Shop::Tools#make",
		"Shop::Solo.via":        "Shop::Solo#up",
		"Shop::Direct#instance": "make", // an instance does not have it
		"Checker#go":            "Stub#push",
		"BusUser#go":            "Bus.push", // only a spec extends it
	} {
		f, ok := got[caller]
		if !ok {
			t.Errorf("no symbol %s", caller)
			continue
		}
		var calls []string
		for _, r := range f.Relations {
			if r.Kind == facts.RelCalls {
				calls = append(calls, r.Target)
			}
		}
		if !slices.Contains(calls, want) {
			t.Errorf("%s calls %v, want %s", caller, calls, want)
		}
	}
	for name, f := range got {
		if _, left := f.Prop(facts.PropSuperMixins); left {
			t.Errorf("%s keeps the working prop", name)
		}
	}
}
