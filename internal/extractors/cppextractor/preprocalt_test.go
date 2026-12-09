package cppextractor

import (
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// A header stands in for a library it otherwise includes: the library's type is the
// one a caller seeing both means, as the default build does.
func TestCppTypeOfAnElseBranchYieldsToTheIncludedOne(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"src/include/db/queue.hpp":         "#pragma once\n#ifndef NO_THREADS\n#include \"concurrentqueue.h\"\n#else\nnamespace mc {\nstruct Token { bool valid() const { return true; } };\n}\n#endif\n",
		"third_party/cq/concurrentqueue.h": "#pragma once\nnamespace mc {\nstruct Token { bool valid() const; };\nbool Token::valid() const { return true; }\n}\n",
		"src/parallel/sched.cpp":           "#include \"db/queue.hpp\"\nbool Run() { mc::Token t; return t.valid(); }\n",
	})
	run := mustFact(t, ff, "src/parallel.Run")
	if !hasRelation(run, facts.RelInstantiates, "third_party/cq.mc::Token") {
		t.Errorf("Run should instantiate the library's Token, got %+v", run.Relations)
	}
	if !hasRelation(run, facts.RelCalls, "third_party/cq.mc::Token::valid") {
		t.Errorf("Run should call the library's Token::valid, got %+v", run.Relations)
	}
	for _, f := range ff {
		if f.PropAny(propPreprocAlternative) != nil {
			t.Errorf("the alternative mark is resolution's only, got it on %s", f.Name)
		}
	}
}

// A file that includes the library in its #if branch and declares the stand-in in
// its #else constructs the library's type.
func TestCppConstructionBesideAnElseStandInIsTheIncludedType(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"Post/OctreePost.h":       "class OctreePost {\n public:\n  OctreePost(int v);\n};\n",
		"Post/OctreePost.cpp":     "#include \"OctreePost.h\"\nOctreePost::OctreePost(int v) {}\n",
		"Mesh/BoundaryLayers.cpp": "#if defined(HAVE_POST)\n#include \"OctreePost.h\"\n#else\nclass OctreePost {\n  int dummy;\n};\n#endif\nvoid run() { OctreePost *o = new OctreePost(1); }\n",
	})
	if run := mustFact(t, ff, "Mesh.run"); !hasRelation(run, facts.RelInstantiates, "Post.OctreePost") {
		t.Errorf("run constructs the included OctreePost, got %+v", run.Relations)
	}
}
