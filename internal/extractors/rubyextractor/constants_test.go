package rubyextractor

import (
	"context"
	"slices"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// extractConstRepo writes files under a temporary directory and extracts them together.
func extractConstRepo(t *testing.T, files map[string]string) []facts.Fact {
	t.Helper()
	dir := t.TempDir()
	var names []string
	for name, src := range files {
		writeFile(t, dir, name, src)
		names = append(names, name)
	}
	slices.Sort(names)
	ff, err := New().Extract(context.Background(), dir, names)
	if err != nil {
		t.Fatal(err)
	}
	return ff
}

func constRel(ff []facts.Fact, name, kind, target string) bool {
	for _, f := range ff {
		if f.Name != name {
			continue
		}
		for _, r := range f.Relations {
			if r.Kind == kind && r.Target == target {
				return true
			}
		}
	}
	return false
}

func wantConst(t *testing.T, ff []facts.Fact, name, kind, target string) {
	t.Helper()
	if constRel(ff, name, kind, target) {
		return
	}
	for _, f := range ff {
		if f.Name == name {
			t.Logf("%s: %v", name, f.Relations)
		}
	}
	t.Errorf("%s -%s-> %s: missing", name, kind, target)
}

func denyConst(t *testing.T, ff []facts.Fact, name, kind, target string) {
	t.Helper()
	if constRel(ff, name, kind, target) {
		t.Errorf("%s -%s-> %s: must not be drawn", name, kind, target)
	}
}

func TestConstantsResolveThroughLexicalNesting(t *testing.T) {
	ff := extractConstRepo(t, map[string]string{
		"lib/rw/action/fbff.rb": "module Rw\n  module Action\n    class Fbff\n      LIMIT = 3\n      def call; end\n    end\n    class Empty < StandardError; end\n  end\nend\n",
		"lib/rw/action.rb":      "module Rw\n  module Action\n    class Near\n      def go; Fbff; end\n    end\n  end\nend\n",
		// A top-level namesake with the same inner class.
		"lib/action/fbff.rb": "module Action\n  class Fbff\n    def call; end\n  end\n  class Alone; end\nend\n",
		"lib/rw/fetch.rb": `module Rw
  class Fetch
    LIST = [Action::Fbff]
    def reports; [Action::Fbff]; end
    def build; Action::Fbff.new.call; end
    def find; Action::Fbff.find(1); end
    def limit; Action::Fbff::LIMIT; end
    def top; ::Action::Fbff; end
    def top_new; ::Action::Fbff.new; end
    def rescued
      reports
    rescue Action::Empty
      nil
    end
    def gem; Zip::File.open("x"); end
    def gem_value; Zip::Entry; end
    def other; Action::Alone; end
    class << self
      def all; Action::Fbff; end
    end
  end
end
`,
		// One nesting level: Rw's constants are not visible.
		"lib/rw/compact.rb": "class Rw::Compact\n  def reports; Action::Fbff; end\nend\n",
	})
	wantConst(t, ff, "Rw::Fetch", facts.RelCalls, "Rw::Action::Fbff")
	// The assignment declares the constant and is no use of it.
	denyConst(t, ff, "Rw::Fetch", facts.RelCalls, "Rw::Fetch::LIST")
	wantConst(t, ff, "Rw::Fetch#reports", facts.RelCalls, "Rw::Action::Fbff")
	denyConst(t, ff, "Rw::Fetch#reports", facts.RelCalls, "Action::Fbff")
	wantConst(t, ff, "Rw::Fetch#build", facts.RelCalls, "Rw::Action::Fbff#call")
	wantConst(t, ff, "Rw::Fetch#build", facts.RelInstantiates, "Rw::Action::Fbff")
	wantConst(t, ff, "Rw::Fetch#find", facts.RelCalls, "Rw::Action::Fbff.find")
	wantConst(t, ff, "Rw::Fetch#limit", facts.RelCalls, "Rw::Action::Fbff::LIMIT")
	wantConst(t, ff, "Rw::Fetch#top", facts.RelCalls, "Action::Fbff")
	denyConst(t, ff, "Rw::Fetch#top", facts.RelCalls, "Rw::Action::Fbff")
	wantConst(t, ff, "Rw::Fetch#top_new", facts.RelInstantiates, "Action::Fbff")
	wantConst(t, ff, "Rw::Fetch#rescued", facts.RelCalls, "Rw::Action::Empty")
	wantConst(t, ff, "Rw::Fetch#gem", facts.RelCalls, "Zip::File.open")
	wantConst(t, ff, "Rw::Fetch#gem_value", facts.RelCalls, "Zip::Entry")
	// Ruby finds Rw::Action and stops there; ::Action is not tried.
	wantConst(t, ff, "Rw::Fetch#other", facts.RelCalls, "Action::Alone")
	wantConst(t, ff, "Rw::Fetch.all", facts.RelCalls, "Rw::Action::Fbff")
	wantConst(t, ff, "Rw::Compact#reports", facts.RelCalls, "Action::Fbff")
	denyConst(t, ff, "Rw::Compact#reports", facts.RelCalls, "Rw::Action::Fbff")
	wantConst(t, ff, "Rw::Action::Near#go", facts.RelCalls, "Rw::Action::Fbff")
	for _, f := range ff {
		for _, p := range []string{propSingletonBody, propAssignedConsts} {
			if f.PropAny(p) != nil {
				t.Errorf("%s: %s left the extractor", f.Name, p)
			}
		}
	}
}

func TestConstantsResolveThroughAncestors(t *testing.T) {
	ff := extractConstRepo(t, map[string]string{
		"lib/base.rb":   "class Base\n  class Error < StandardError; end\nend\n",
		"lib/tools.rb":  "module Tools\n  class Hammer; end\n  class Error < StandardError; end\nend\n",
		"lib/extra.rb":  "module Extra\n  class Nail; end\nend\n",
		"lib/worker.rb": "class Worker < Base\n  include Tools\n  extend Extra\n  def go; [Error, Hammer, Nail]; end\n  class Inner\n    def go; Hammer; end\n  end\n  class << self\n    def all; Hammer; end\n  end\nend\n",
		"lib/sub.rb":    "class Sub < Worker\n  def go; Worker::Hammer; end\nend\n",
	})
	// The module mixed in comes before the superclass.
	wantConst(t, ff, "Worker#go", facts.RelCalls, "Tools::Error")
	wantConst(t, ff, "Worker#go", facts.RelCalls, "Tools::Hammer")
	// extend adds no constants, the ancestors of an outer scope are not searched, and
	// a singleton class does not have its class's.
	wantConst(t, ff, "Worker#go", facts.RelCalls, "Nail")
	wantConst(t, ff, "Worker::Inner#go", facts.RelCalls, "Hammer")
	wantConst(t, ff, "Worker.all", facts.RelCalls, "Hammer")
	wantConst(t, ff, "Sub#go", facts.RelCalls, "Tools::Hammer")
}

func TestSupertypesResolveWhereTheyAreWritten(t *testing.T) {
	ff := extractConstRepo(t, map[string]string{
		"lib/base.rb":      "class Base; end\n",
		"lib/shop/base.rb": "module Shop\n  class Base < Base; end\nend\n",
		"lib/shop/cart.rb": "module Shop\n  class Cart < Base\n    include Traits::Priced\n    def total; end\n  end\nend\n",
		"lib/shop/flat.rb": "class Shop::Flat < Base\nend\n",
		"lib/shop/root.rb": "module Shop\n  class Root < ::Base; end\nend\n",
		// No file declares Shop::Traits: an autoloader makes it from the directory.
		"lib/shop/traits/priced.rb": "module Shop::Traits::Priced\n  def price; end\nend\n",
	})
	wantConst(t, ff, "Shop::Base", facts.RelImplements, "Base")
	wantConst(t, ff, "Shop::Cart", facts.RelImplements, "Shop::Base")
	wantConst(t, ff, "Shop::Cart -> Traits::Priced", facts.RelImplements, "Shop::Traits::Priced")
	wantConst(t, ff, "Shop::Cart", facts.RelCalls, "Shop::Traits::Priced")
	wantConst(t, ff, "Shop::Flat", facts.RelImplements, "Base")
	wantConst(t, ff, "Shop::Root", facts.RelImplements, "Base")
	for _, f := range ff {
		if f.Name == "Shop::Cart" && f.Kind == facts.KindSymbol && f.PropString("superclass") != "Base" {
			t.Errorf("superclass = %q", f.PropString("superclass"))
		}
	}
}

func TestConstantsAssignedInABody(t *testing.T) {
	ff := extractConstRepo(t, map[string]string{
		"lib/filters.rb":      "class Filters\n  def self.cast; end\nend\nclass Result; end\n",
		"lib/feed/filters.rb": "module Feed\n  class Filters\n    ALL = 1\n    def self.cast; end\n  end\nend\n",
		"lib/feed/page.rb":    "class Feed::Page\n  Filters = Feed::Filters\n  Result = Struct.new(:a)\n  def go\n    Filters.cast\n    Filters::ALL\n    Result.new\n  end\nend\n",
	})
	wantConst(t, ff, "Feed::Page#go", facts.RelCalls, "Feed::Filters.cast")
	wantConst(t, ff, "Feed::Page#go", facts.RelCalls, "Feed::Filters::ALL")
	wantConst(t, ff, "Feed::Page#go", facts.RelInstantiates, "Feed::Page::Result")
	denyConst(t, ff, "Feed::Page#go", facts.RelInstantiates, "Result")
}

// A module of the same path in a namespace around the caller is mixed into the class
// by code that computes its name.
func TestInstanceMethodOfADynamicMixin(t *testing.T) {
	ff := extractConstRepo(t, map[string]string{
		"lib/mailer.rb":       "class Mailer\n  def send_it; end\nend\n",
		"pro/lib/mailer.rb":   "module Pro\n  module Mailer\n    class Draft; end\n    def alert; end\n  end\nend\n",
		"pro/lib/queue.rb":    "class Pro::Queue\n  def push; end\nend\nclass Queueing; end\n",
		"pro/lib/notifier.rb": "module Pro\n  class Notifier\n    def go; ::Mailer.new.alert; end\n    def draft; ::Mailer::Draft; end\n    def one; ::Queueing.new.push; end\n  end\nend\n",
	})
	wantConst(t, ff, "Pro::Notifier#go", facts.RelCalls, "Pro::Mailer#alert")
	wantConst(t, ff, "Pro::Notifier#draft", facts.RelCalls, "Pro::Mailer::Draft")
	denyConst(t, ff, "Pro::Notifier#one", facts.RelCalls, "Pro::Queue#push")
}

func TestReopenedTopLevelClassKeepsItsName(t *testing.T) {
	ff := extractConstRepo(t, map[string]string{
		"plugin/post.rb": "module Plugin\n  class ::Post\n    def extra; Helper; end\n    class Part; end\n  end\n  class Helper; end\n  def self.go; ::Post::Part; end\nend\n",
	})
	// `class ::Post` is still written inside Plugin.
	wantConst(t, ff, "Plugin::::Post#extra", facts.RelCalls, "Plugin::Helper")
	wantConst(t, ff, "Plugin.go", facts.RelCalls, "Plugin::::Post::Part")
}

// A module only Concern's own hook reaches, and one mixed in by `class << base`.
func TestClassMethodsModulesAreReferenced(t *testing.T) {
	ff := extractConstRepo(t, map[string]string{
		"lib/cached.rb": "module Cached\n  extend ActiveSupport::Concern\n  module ClassMethods\n    def warm; end\n  end\nend\n",
		"lib/patch.rb":  "module Patch\n  def self.included(base)\n    class << base\n      prepend ClassMethods\n    end\n  end\n  module ClassMethods\n    def warm; end\n  end\nend\n",
		"lib/plain.rb":  "module Plain\n  module ClassMethods\n    def warm; end\n  end\nend\n",
	})
	wantConst(t, ff, "Cached", facts.RelNames, "Cached::ClassMethods")
	wantConst(t, ff, "Patch.included", facts.RelCalls, "Patch::ClassMethods")
	denyConst(t, ff, "Plain", facts.RelNames, "Plain::ClassMethods")
}
