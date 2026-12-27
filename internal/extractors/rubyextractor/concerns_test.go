package rubyextractor

import (
	"slices"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// A concern hands its class methods to the class that includes it, however it writes them.
func TestConcernClassMethods_BelongToTheIncludingClass(t *testing.T) {
	got := symbolsByName(extractConstRepo(t, map[string]string{
		"lib/concerns.rb": `module Finders
  extend ActiveSupport::Concern
  class_methods do
    LIMIT = 3
    def build(x); norm(x); end
    def norm(x); LIMIT; end
    def spawn; new.fill; end
    def shows; define_method(:show) { shown }; end

    private

    def hidden; end
  end
  def fill; self.class.norm(1); end
  def shown; end
end

module Tools
  def make(x); end
end

module Wired
  extend ActiveSupport::Concern
  included do
    extend Tools
    def self.direct; end
    class << self
      def eigen; end
    end
    def each; end
    def self.back; listed; end
  end
  class_methods do
    def listed; direct; end
  end
end

module Outer
  extend ActiveSupport::Concern
  include Finders
  include Wired
  class_methods do
    def build(x); super; end
  end
end
`,
		"lib/models.rb": `class Bare
  include Finders
end
class Wide
  include Wired
end
class Both
  include Outer
end
class Post
  include Finders
  def self.build(x); super; end
end
class Page
  include Wired
  def self.make(x); super; end
end
`,
		"lib/caller.rb": `class Caller
  def block; Bare.build(1); end
  def extended; Wide.make(1); end
  def direct; Wide.direct; end
  def eigen; Wide.eigen; end
  def nearest; Both.build(1); end
  def nested; Both.norm(1); end
  def nested_hook; Both.make(1); end
  def nested_direct; Both.direct; end
  def not_the_concern; Wired.make(1); end
end
`,
	}))
	for caller, want := range map[string]string{
		"Caller#block":                "Finders::ClassMethods#build",
		"Caller#extended":             "Tools#make",
		"Caller#direct":               "Wired.direct",
		"Caller#eigen":                "Wired.eigen",
		"Caller#nearest":              "Outer::ClassMethods#build",
		"Caller#nested":               "Finders::ClassMethods#norm",
		"Caller#nested_hook":          "Tools#make",
		"Caller#nested_direct":        "Wired.direct",
		"Caller#not_the_concern":      "Wired.make",
		"Wired::ClassMethods#listed":  "Wired.direct",
		"Wired.back":                  "Wired::ClassMethods#listed",
		"Post.build":                  "Finders::ClassMethods#build",
		"Page.make":                   "Tools#make",
		"Finders::ClassMethods#build": "Finders::ClassMethods#norm",
		"Finders::ClassMethods#spawn": "Finders#fill",
		"Finders::ClassMethods#shows": "Finders#shown",
		"Finders#fill":                "Finders::ClassMethods#norm",
	} {
		f, ok := got[caller]
		if !ok {
			t.Errorf("no symbol %s", caller)
			continue
		}
		if !f.HasRelation(facts.RelCalls, want) {
			t.Errorf("%s has %v, want a call to %s", caller, f.Relations, want)
		}
	}
	for _, name := range []string{"Finders#shown", "Finders::LIMIT", "Wired#each"} {
		if _, ok := got[name]; !ok {
			t.Errorf("no symbol %s", name)
		}
	}
	if got["Finders#shown"].PropBool("exported") != true || got["Finders::ClassMethods#hidden"].PropBool("exported") {
		t.Error("private in the block is private there and nowhere else")
	}
	for name, f := range got {
		for _, p := range []string{facts.PropSuperMixins, propHookMethod} {
			if _, left := f.Prop(p); left {
				t.Errorf("%s keeps the working prop %s", name, p)
			}
		}
	}
	if kinds := got["Finders"].Relations; !slices.Contains(kinds, facts.Relation{Kind: facts.RelNames, Target: "Finders::ClassMethods"}) {
		t.Errorf("Finders does not name its ClassMethods: %v", kinds)
	}
}
