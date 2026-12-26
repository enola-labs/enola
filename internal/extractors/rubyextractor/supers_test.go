package rubyextractor

import (
	"slices"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// super runs what Ruby's lookup finds after the class's own method, wherever the
// ancestor is declared, and gets no edge where the lookup leaves the repository.
func TestSuper_RunsTheAncestorsMethod(t *testing.T) {
	got := symbolsByName(extractConstRepo(t, map[string]string{
		"lib/repo.rb": `module Shop
  module Loud
    def save(rows); super; end
    def tag; end
  end
  module Late
    def tag; end
  end
  module Track
    module ClassMethods
      def track; end
    end
  end
  class Repo
    attr_reader :size
    def initialize(a); end
    def save(rows); end
    def self.build; end
    def self.track; end
    def self.save; end
  end
end
`,
		"lib/kids.rb": `module Shop
  class Kid < Repo
    include Track
    def initialize(a, b)
      super(a)
    end
    def save(rows); super; end
    def size; super; end
    def self.build; super(); end
    def self.track; super; end
    class << self
      def save; super.tap { |x| x }; end
    end
  end
  class Mixed < Repo
    include Loud
    include Late
    def save(rows); super; end
    def tag; super; end
  end
  class Both < Repo
    include Loud, Late
    def tag; super; end
  end
  class Fronted < Repo
    prepend Loud
    def save(rows); super; end
  end
  class Under < Fronted
    def save(rows); super; end
  end
  class Outside < Vendor::Base
    def save(rows); super; end
    def alone; super; end
  end
  class Unknown < Repo
    include Vendor.mod(:x)
    def save(rows); super; end
  end
  class Dyn < Struct.new(:save)
    def save; super; end
  end
end
`}))
	for name, want := range map[string]struct {
		calls      []string
		unresolved []string
	}{
		"Shop::Kid#initialize": {[]string{"Shop::Repo#initialize"}, nil},
		"Shop::Kid#save":       {[]string{"Shop::Repo#save"}, nil},
		"Shop::Kid#size":       {nil, []string{"size"}},
		"Shop::Kid.build":      {[]string{"Shop::Repo.build"}, nil},
		"Shop::Kid.track":      {[]string{"Shop::Track::ClassMethods#track"}, nil},
		"Shop::Kid.save":       {[]string{"Shop::Repo.save"}, nil},
		"Shop::Mixed#save":     {[]string{"Shop::Loud#save"}, nil},
		"Shop::Mixed#tag":      {[]string{"Shop::Late#tag"}, nil},
		"Shop::Both#tag":       {[]string{"Shop::Loud#tag"}, nil},
		"Shop::Fronted#save":   {[]string{"Shop::Repo#save"}, nil},
		"Shop::Under#save":     {[]string{"Shop::Loud#save"}, nil},
		"Shop::Loud#save":      {nil, []string{"save"}},
		"Shop::Outside#save":   {nil, []string{"save"}},
		"Shop::Outside#alone":  {nil, []string{"alone"}},
		"Shop::Unknown#save":   {nil, []string{"save"}},
		"Shop::Dyn#save":       {nil, []string{"save"}},
	} {
		f, ok := got[name]
		if !ok {
			t.Errorf("no symbol %s", name)
			continue
		}
		var calls []string
		for _, r := range f.Relations {
			if r.Kind == facts.RelCalls && r.Target != "tap" {
				calls = append(calls, r.Target)
			}
		}
		if !slices.Equal(calls, want.calls) || !slices.Equal(f.PropStrings(facts.PropUnresolvedSuper), want.unresolved) {
			t.Errorf("%s calls %v, unresolved %v; want %v, %v", name, calls, f.PropStrings(facts.PropUnresolvedSuper), want.calls, want.unresolved)
		}
	}
}
