package rubyextractor

import (
	"slices"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// A call on self or on a new object reaches the instance methods of the modules mixed
// into the class: after its own, before its superclass's, the last one included first.
func TestIncludedModule_AnswersInstanceMethodCalls(t *testing.T) {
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
    def twice; self.class.twice; end
    def within; deep; end
  end
  module Late
    def make(x); end
  end
  module Front
    def own; super; end
    def front; end
  end
end
`,
		"lib/user.rb": `module Shop
  class Parent
    def parents; end
    def high; end
  end
  class Direct < Parent
    include Tools
    prepend Front
    def own; end
    def self.twice; end
    def bare; make(1); end
    def chain; deep; end
    def mine; own; end
    def ahead; front; end
    def over; parents; end
    def up; high; end
    def on_class; self.class.twice; end
    def on_class_only; self.class.make(1); end
    def both; self.class.twice; twice; end
    def self.from_class; make(1); end
  end
  class Child < Direct
    def inherited; make(1); end
  end
  class Two
    include Tools
    include Vendor::Thing
    include Late
    def last; make(1); end
    def past; own; end
  end
  class Caller
    def fresh; Direct.new.make(1); end
    def typed; d = Direct.new; d.make(1); end
  end
end
`,
		"lib/bus.rb": `class Bus
  def go; push(1); end
end
`,
		"spec/support/stub.rb": `module Stub
  def push(x); end
end
class Bus
  include Stub
end
class Checker
  include Stub
  def go; push(1); end
end
`,
	})
	got := symbolsByName(all)
	for caller, want := range map[string][]string{
		"Shop::Direct#bare":          {"Shop::Tools#make"},
		"Shop::Direct#chain":         {"Shop::Base#deep"},
		"Shop::Direct#mine":          {"Shop::Direct#own"}, // which the prepended one calls with super
		"Shop::Direct#ahead":         {"Shop::Front#front"},
		"Shop::Direct#over":          {"Shop::Tools#parents"},
		"Shop::Direct#up":            {"Shop::Parent#high"},
		"Shop::Direct#on_class":      {"Shop::Direct.twice"},
		"Shop::Direct#on_class_only": {"make"}, // include gives the class nothing
		"Shop::Direct#both":          {"Shop::Direct.twice", "Shop::Tools#twice"},
		"Shop::Direct.from_class":    {"make"},
		"Shop::Child#inherited":      {"Shop::Tools#make"},
		"Shop::Tools#within":         {"Shop::Base#deep"},
		"Shop::Tools#twice":          {"twice"}, // the class that includes it has it
		"Shop::Two#last":             {"Shop::Late#make"},
		"Shop::Two#past":             {"Shop::Tools#own"},
		"Shop::Caller#fresh":         {"Shop::Tools#make"},
		"Shop::Caller#typed":         {"Shop::Tools#make"},
		"Bus#go":                     {"push"}, // only a spec includes it
		"Checker#go":                 {"Stub#push"},
	} {
		f, ok := got[caller]
		if !ok {
			t.Errorf("no symbol %s", caller)
			continue
		}
		var calls []string
		for _, r := range f.Relations {
			if r.Kind == facts.RelCalls && r.Target != "Shop::Direct" && r.Target != "Shop::Direct.new" {
				calls = append(calls, r.Target)
			}
		}
		slices.Sort(calls)
		if !slices.Equal(calls, want) {
			t.Errorf("%s calls %v, want %v", caller, calls, want)
		}
		if _, left := f.Prop(propClassCalls); left {
			t.Errorf("%s keeps the working prop", caller)
		}
	}
}

// A route whose action a concern declares is served by the concern's method.
func TestRoute_ServedByAnActionOfAnIncludedConcern(t *testing.T) {
	ix := buildHandlerIndex([]facts.Fact{
		{Kind: facts.KindSymbol, Name: "Shared#update", Props: map[string]any{"symbol_kind": facts.SymbolMethod}},
		{Kind: facts.KindSymbol, Name: "ItemsController", Props: map[string]any{
			"symbol_kind": facts.SymbolClass, facts.PropSuperMixins: []string{"include Shared"}}},
	})
	if got := ix.resolve("ItemsController#update"); got != "Shared#update" {
		t.Errorf("resolve = %q", got)
	}
}

// attr_accessor in `class << self` declares a method of the class, not of its instances.
func TestEigenclassAccessor_IsTheClassesOwn(t *testing.T) {
	all := extractConstRepo(t, map[string]string{
		"app/conf.rb": `class Conf
  class << self
    attr_accessor :data
  end
  attr_reader :size
  def on_class; self.class.data; end
  def on_self; size; end
end
class Kid < Conf
  def inherited; self.class.data; end
end
class User
  def go; Conf.data; end
end
module Store
  extend ActiveSupport::Concern
  included do
    class << self
      attr_accessor :stored
    end
  end
  class_methods do
    def names; stored; end
  end
end
class Kept
  include Store
  def all; self.class.stored; end
end
`,
	})
	got := symbolsByName(all)
	if _, ok := got["Conf#data"]; ok {
		t.Error("the class's accessor is named as an instance's")
	}
	for caller, want := range map[string]string{
		"Conf#on_class": "Conf.data", "Conf#on_self": "Conf#size", "Kid#inherited": "Conf.data", "User#go": "Conf.data",
		"Store::ClassMethods#names": "Store.stored", "Kept#all": "Store.stored",
	} {
		if f := got[caller]; !hasCall(f, want) {
			t.Errorf("%s: %v, want a call to %s", caller, f.Relations, want)
		}
	}
}
