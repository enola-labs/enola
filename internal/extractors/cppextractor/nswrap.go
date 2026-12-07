package cppextractor

import (
	"path"
	"strings"

	"github.com/enola-labs/enola/internal/facts"
)

// namespaceProp marks an include written inside a named namespace block with
// that namespace, for wrappedIncludes. It is removed once read.
const namespaceProp = "include_namespace"

// wrappedIncludes finds the project files #included only inside one named
// namespace: `namespace N {` then `#include "mesh.h"`. The compiler reads such a
// file as part of N, so what it declares is N::name; extracted on its own it
// would be name, and the includer's out-of-line definitions (N::Class::method)
// would name a class that does not exist. A file also included outside a
// namespace, or inside two different ones, is two different things to the
// compiler and is left as written. The result maps file index to namespace path.
func wrappedIncludes(perFileFacts [][]facts.Fact, files []string) map[int][]string {
	index := map[string]int{}
	bySuffix := map[string][]int{}
	for i, f := range files {
		index[f] = i
		for p := f; ; {
			bySuffix[p] = append(bySuffix[p], i)
			cut := strings.IndexByte(p, '/')
			if cut < 0 {
				break
			}
			p = p[cut+1:]
		}
	}
	resolve := func(from, inc string) int {
		inc = path.Clean(strings.ReplaceAll(inc, "\\", "/"))
		if i, ok := index[path.Join(path.Dir(from), inc)]; ok {
			return i
		}
		if c := bySuffix[inc]; len(c) == 1 {
			return c[0]
		}
		return -1
	}
	seen := map[int]string{} // file -> namespace it is included in ("" outside one)
	mixed := map[int]bool{}
	for i, fileFacts := range perFileFacts {
		for j := range fileFacts {
			f := &fileFacts[j]
			if f.Kind != facts.KindDependency || f.PropString("include_style") != "quoted" {
				continue
			}
			ns := f.PropString(namespaceProp)
			if ns != "" {
				delete(f.Props, namespaceProp)
			}
			target := resolve(files[i], f.PropString("include"))
			if target < 0 || target == i {
				continue
			}
			if prev, ok := seen[target]; ok && prev != ns {
				mixed[target] = true
			}
			seen[target] = ns
		}
	}
	out := map[int][]string{}
	for target, ns := range seen {
		if ns != "" && !mixed[target] {
			out[target] = strings.Split(ns, "::")
		}
	}
	return out
}
