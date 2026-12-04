package tsextractor

import (
	"slices"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

func TestValueRefs_ModuleValuesAreNamed(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"src/validators.ts": `export const isValid = (v: string) => v.length > 0
export function shout(s: string) { return s }`,
		"src/machines/accounts.ts": `import { isValid, shout } from "../validators"
const listQuery = gql` + "`query List { list { id } }`" + `
type Q = typeof listQuery
export const machine = factory("accounts").withConfig({
  services: {
    fetchData: async () => post({ query: listQuery.loc?.source.body }),
    shadowed: async (listQuery: string) => post({ query: listQuery }),
    keyed: async () => ({ listQuery: 1, isValid: 2 }),
  },
})
export const rules = () => ({ name: { isValid } })
const ruleSet = { email: { required: isValid, shout }, list: [listQuery], check(v: string) { return isValid(v) } }
export function run(): Q { return shout("x") }`,
	}, false)

	fetch, _ := findFact(ff, "src/machines.machine.services.fetchData")
	if !hasRelation(fetch, facts.RelNames, "src/machines.listQuery") {
		t.Errorf("fetchData does not name the query it sends: %v", fetch.Relations)
	}
	machine, _ := findFact(ff, "src/machines.machine")
	for _, m := range []string{"fetchData", "shadowed", "keyed"} {
		if !hasRelation(machine, facts.RelHasMethod, "src/machines.machine.services."+m) {
			t.Errorf("machine does not hold its member %s: %v", m, machine.Relations)
		}
	}
	rules, _ := findFact(ff, "src/machines.rules")
	if !hasRelation(rules, facts.RelNames, "src.isValid") {
		t.Errorf("rules does not name the imported validator it lists: %v", rules.Relations)
	}

	ruleSet, _ := findFact(ff, "src/machines.ruleSet")
	for _, want := range []string{"src.isValid", "src.shout", "src/machines.listQuery"} {
		if !hasRelation(ruleSet, facts.RelNames, want) {
			t.Errorf("a data object does not name %s, which it lists: %v", want, ruleSet.Relations)
		}
	}
	for name, not := range map[string][]string{
		"src/machines.machine.services.shadowed": {"src/machines.listQuery"},                // a parameter shadows it
		"src/machines.machine.services.keyed":    {"src/machines.listQuery", "src.isValid"}, // property keys
		"src/machines.run":                       {"src/machines.listQuery"},                // a type position
	} {
		f, ok := findFact(ff, name)
		if !ok {
			t.Fatalf("no symbol %s", name)
		}
		for _, target := range not {
			if hasRelation(f, facts.RelNames, target) {
				t.Errorf("%s names %s: %v", name, target, f.Relations)
			}
		}
	}
	run, _ := findFact(ff, "src/machines.run")
	if hasRelation(run, facts.RelNames, "src.shout") || !hasRelation(run, facts.RelCalls, "src.shout") {
		t.Errorf("a call stays a call: %v", run.Relations)
	}
}

// An Options API component's options object is no symbol; the values it lists are
// the file's references.
func TestValueRefs_VueOptionsObject(t *testing.T) {
	ff := extractVue(t, map[string]string{
		"src/helpers/validators.ts": `export const isPhone = (v: string) => true`,
		"src/pages/Phone.vue": `<script>
import { isPhone } from '../helpers/validators'
export default {
  validations: { phone: { isPhone } },
}
</script><template><div /></template>`,
	}, false)
	for _, f := range ff {
		if f.Kind == facts.KindFileRef && f.File == "src/pages/Phone.vue" && hasRelation(f, facts.RelNames, "src/helpers.isPhone") {
			return
		}
	}
	t.Errorf("the options object's validator is not named by the file")
}

// An enum the file declares and reads only as `Enum.Member` is used: the member
// access names the enum, in a variable's value, a function body and file scope. A
// type annotation is not a value read, and a parameter of the same name shadows it.
func TestValueRefs_LocalEnumMemberAccess(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"src/kinds.ts": `export enum PlainKind { Single = "single", Double = "double" }
enum BodyKind { X = 1 }
export const enum ConstKind { Y = 2 }
enum TypeOnly { Z = 3 }
export const KIND_LABELS = new Map<PlainKind, string>([[PlainKind.Single, "One"]])
export function bodyUse(): number { return BodyKind.X + ConstKind.Y }
export function annotated(k: TypeOnly): number { return 0 }
export function shadow(BodyKind: { X: number }): number { return BodyKind.X }
if (PlainKind.Double) { console.log("x") }`,
	}, false)

	for name, want := range map[string]string{
		"src.KIND_LABELS": "src.PlainKind",
		"src.bodyUse":     "src.BodyKind",
	} {
		f, ok := findFact(ff, name)
		if !ok {
			t.Fatalf("no symbol %s", name)
		}
		if !hasRelation(f, facts.RelNames, want) {
			t.Errorf("%s does not name the enum %s it reads a member of: %v", name, want, f.Relations)
		}
	}
	body, _ := findFact(ff, "src.bodyUse")
	if !hasRelation(body, facts.RelNames, "src.ConstKind") {
		t.Errorf("bodyUse does not name the const enum ConstKind: %v", body.Relations)
	}
	annotated, _ := findFact(ff, "src.annotated")
	if hasRelation(annotated, facts.RelNames, "src.TypeOnly") {
		t.Errorf("a type annotation names the enum: %v", annotated.Relations)
	}
	shadow, _ := findFact(ff, "src.shadow")
	if hasRelation(shadow, facts.RelNames, "src.BodyKind") {
		t.Errorf("a parameter shadowing the enum names it: %v", shadow.Relations)
	}
	var fileNames bool
	for _, f := range ff {
		if f.Kind == facts.KindFileRef && f.File == "src/kinds.ts" && hasRelation(f, facts.RelNames, "src.PlainKind") {
			fileNames = true
		}
	}
	if !fileNames {
		t.Errorf("a file-scope member read does not name the enum")
	}
}

// A function written inline at file scope has no symbol: a plugin object's method,
// the getter it defines. What it hands on by value is the file's use, as what it
// calls is; a name it binds itself shadows the module's.
func TestValueRefs_InlineFunctionsAtFileScope(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"src/plugins/logger.ts": `export default {
  install(Vue: any) {
    Object.defineProperty(Vue.prototype, '$debug', {
      get: function () {
        return isDebug() ? console.log.bind(console) : noop
      },
    })
  },
}
function isDebug() { return false }
function noop() {}
function shadowed() {}`,
		"src/plugins/register.ts": `function shadowed() {}
app.use((shadowed: any) => shadowed)
export default shadowed`,
	}, false)
	var refs []facts.Relation
	for _, f := range ff {
		if f.Kind == facts.KindFileRef && f.File == "src/plugins/logger.ts" {
			refs = f.Relations
		}
	}
	if !slices.ContainsFunc(refs, func(r facts.Relation) bool { return r.Kind == facts.RelNames && r.Target == "src/plugins.noop" }) {
		t.Errorf("the logger file does not name the function its getter returns: %v", refs)
	}
	for _, f := range ff {
		if f.Kind == facts.KindFileRef && f.File == "src/plugins/register.ts" && hasRelation(f, facts.RelNames, "src/plugins.shadowed") {
			t.Errorf("a parameter of the same name, or the default export, was read as a use: %v", f.Relations)
		}
	}
}
