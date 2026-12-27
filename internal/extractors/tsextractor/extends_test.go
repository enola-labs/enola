package tsextractor

import (
	"slices"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// A subclass has a relation to the class it extends, by the name that class is declared
// under, and none to a base the repository does not declare.
func TestExtends_IsARelationToTheBase(t *testing.T) {
	ff := extractTSRepo(t, map[string]string{
		"src/base/repo.ts": `export class Repo { save() { return 1 } }
export default class Main {}
export const Built = mix(Repo)
`,
		"src/base/index.ts": `export { Repo } from "./repo"
`,
		"src/use/kids.ts": `import { Repo } from "../base"
import { Repo as Aliased } from "../base/repo"
import Main, { Built } from "../base/repo"
import * as ns from "../base/repo"
import { Component } from "react"

interface Saver { save(): number }
export class Kid extends Repo implements Saver {}
export class Al extends Aliased {}
export class Ns extends ns.Repo {}
export class App extends Main {}
export class Local extends Kid {}
export class View extends Component {}
export class Mixed extends mix(Repo) {}
export class FromValue extends Built {}
`,
	})
	for name, want := range map[string][]string{
		"Kid":       {"Saver", "src/base.Repo"},
		"Al":        {"src/base.Repo"},
		"Ns":        {"src/base.Repo"},
		"App":       {"src/base.Main"},
		"Local":     {"src/use.Kid"},
		"View":      nil,
		"Mixed":     nil,
		"FromValue": nil,
	} {
		var got []string
		for _, r := range tsSym(t, ff, "src/use."+name).Relations {
			if r.Kind == facts.RelImplements {
				got = append(got, r.Target)
			}
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("%s implements %v, want %v", name, got, want)
		}
	}
}
