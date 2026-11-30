package cppextractor

import (
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

func basesOf(t *testing.T, ff []facts.Fact, name string) string {
	t.Helper()
	var out []string
	for _, r := range mustFact(t, ff, name).Relations {
		if r.Kind == facts.RelImplements {
			out = append(out, r.Target)
		}
	}
	return strings.Join(out, " ")
}

// A base from a library the project does not hold is not the project's type of that
// name, nor the class itself.
func TestQualifiedBaseOutsideTheProject(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"vm/message.hpp": "namespace app { class Message { public: int id(); }; class Base {}; }\n",
		"vm/trace.hpp": "#include \"message.hpp\"\nnamespace app {\n" +
			"class Mine : public ext::p::Message {};\n" +
			"class Root : public ::ext::Message {};\n" +
			"class Wrapped : public Message {};\n" +
			"class Templated : public ext::Holder<app::Message>::Base {};\n" +
			"template <typename T> class Param : public T::Base {};\n}\n",
		"vm/deque.hpp": "namespace app { template <class T> class deque : public std::deque<T> {}; }\n",
	})
	for name, want := range map[string]string{
		"vm.app::Mine":      "ext::p::Message",
		"vm.app::Root":      "::ext::Message",
		"vm.app::Wrapped":   "vm.app::Message",
		"vm.app::Templated": "ext::Holder::Base",
		"vm.app::Param":     "T::Base",
		"vm.app::deque":     "std::deque",
	} {
		if got := basesOf(t, ff, name); got != want {
			t.Errorf("%s implements %q, want %q", name, got, want)
		}
	}
}

func TestQualifiedBaseBindsToTheTypeItNames(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"lib/base.hpp": `namespace app {
namespace impl { class Base { public: void go(); }; template <class T> class Walker {}; }
class Message {};
class Pool { public: class Task {}; template <class T> class Set { public: struct Entry {}; }; };
}
namespace other { class Message {}; }
class Plain {};
`,
		"lib/use.hpp": `#include "base.hpp"
namespace app {
class Nested : public Pool::Task {};
class Inner : public impl::Base {};
class Full : public app::impl::Base {};
class Args : public impl::Walker<Message> {};
class Other : public other::Message {};
class Global : public ::Plain {};
class Member : public Pool::Set<int>::Entry {};
namespace other_inner { class Message : public app::Message {}; }
}
`,
		// A using-directive outside the class opens the namespace.
		"lib/use.cpp": "#include \"base.hpp\"\nusing namespace app;\nclass Opened : public Pool::Task {};\n",
	})
	for name, want := range map[string]string{
		"lib.app::Nested":               "lib.app::Pool::Task",
		"lib.app::Inner":                "lib.app::impl::Base",
		"lib.app::Full":                 "lib.app::impl::Base",
		"lib.app::Args":                 "lib.app::impl::Walker",
		"lib.app::Other":                "lib.other::Message",
		"lib.app::Global":               "lib.Plain",
		"lib.app::Member":               "lib.app::Pool::Set::Entry",
		"lib.app::other_inner::Message": "lib.app::Message",
		"lib.Opened":                    "lib.app::Pool::Task",
	} {
		if got := basesOf(t, ff, name); got != want {
			t.Errorf("%s implements %q, want %q", name, got, want)
		}
	}
}

// A namespace can take a name from another, and a namespace can have an alias.
func TestQualifiedBaseThroughUsingDeclaration(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"lib/base.hpp": `namespace kit {
namespace impl { class Base {}; }
using impl::Base;
}
namespace k = kit::impl;
`,
		"app/use.cpp": "#include \"../lib/base.hpp\"\n" +
			"class ByUsing : public kit::Base {};\nclass ByAlias : public k::Base {};\n",
		"app2/use.cpp": "class Stranger : public kit::Base {};\n",
	})
	for name, want := range map[string]string{
		"app.ByUsing":   "lib.kit::impl::Base",
		"app.ByAlias":   "lib.kit::impl::Base",
		"app2.Stranger": "kit::Base",
	} {
		if got := basesOf(t, ff, name); got != want {
			t.Errorf("%s implements %q, want %q", name, got, want)
		}
	}
	for _, f := range ff {
		for _, r := range f.Relations {
			if r.Kind == relScopeAlias {
				t.Errorf("%s keeps %+v", f.Name, r)
			}
		}
	}
}

// Member lookup follows the base that was bound.
func TestQualifiedBaseMembersAreInherited(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"lib/a.hpp": `namespace n { class Pool { public: class Task { public: void run(); }; }; class Task { public: void run(); }; }
namespace n { class Job : public Pool::Task { public: void go() { run(); } }; }
`,
	})
	if f := mustFact(t, ff, "lib.n::Job::go"); !hasRelation(f, facts.RelCalls, "lib.n::Pool::Task::run") {
		t.Errorf("go calls Pool::Task::run: %+v", f.Relations)
	}
}
