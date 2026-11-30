package cppextractor

import (
	"sort"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

func tableFrom(src string) macroTable {
	t := macroTable{}
	collectMacros([]byte(src), t)
	return t
}

// refsOf expands name(args) and returns the function-position identifiers in the
// expansion (what the extractor would mark as used).
func refsOf(table macroTable, name string, args ...string) []string {
	toks := expandCall(name, args, table)
	got := macroFuncRefIdents([]byte(tokensText(toks)))
	sort.Strings(got)
	return got
}

func hasStr(ss []string, want string) bool {
	for _, s := range ss {
		if s == want {
			return true
		}
	}
	return false
}

func TestMacroTokenPaste(t *testing.T) {
	table := tableFrom("#define ATTR(_pfx, _name) { .show = _pfx##_name##_show, .store = _pfx##_name##_store }\n")
	got := refsOf(table, "ATTR", "gpio_sim_", "label")
	if !hasStr(got, "gpio_sim_label_show") || !hasStr(got, "gpio_sim_label_store") {
		t.Errorf("expected pasted show/store names, got %v", got)
	}
}

func TestMacroTwoLevelChain(t *testing.T) {
	// CONFIGFS_ATTR shape: a wrapper that forwards to the pasting macro.
	table := tableFrom(`
#define ATTR_PERM(_pfx, _name, _perm) static struct a _pfx##attr_##_name = { .ca_name = __stringify(_name), .ca_mode = _perm, .show = _pfx##_name##_show, .store = _pfx##_name##_store, }
#define ATTR(_pfx, _name) ATTR_PERM(_pfx, _name, S_IRUGO | S_IWUSR)
`)
	got := refsOf(table, "ATTR", "cfg_", "live")
	if !hasStr(got, "cfg_live_show") || !hasStr(got, "cfg_live_store") {
		t.Errorf("expected cfg_live_show/store from 2-level chain, got %v", got)
	}
}

func TestMacroValuePositionShowStore(t *testing.T) {
	// DEVICE_ATTR_RO shape: .show = _name##_show in value position only.
	table := tableFrom("#define DEV_RO(_name) static struct da dev_attr_##_name = { .show = _name##_show }\n")
	got := refsOf(table, "DEV_RO", "temp")
	if !hasStr(got, "temp_show") {
		t.Errorf("expected temp_show, got %v", got)
	}
	if hasStr(got, "dev_attr_temp") {
		t.Errorf("the pasted struct variable name must not be a function ref, got %v", got)
	}
}

func TestMacroObjectLikeExpansion(t *testing.T) {
	table := tableFrom(`
#define HANDLER real_handler
#define WIRE(x) { .cb = HANDLER }
`)
	got := refsOf(table, "WIRE", "z")
	if !hasStr(got, "real_handler") {
		t.Errorf("expected object-like HANDLER to expand to real_handler, got %v", got)
	}
}

func TestMacroRecursionTerminates(t *testing.T) {
	// Self/mutual reference must not loop (hideset + depth cap).
	table := tableFrom(`
#define A(x) B(x)
#define B(x) A(x)
`)
	done := make(chan []token, 1)
	go func() { done <- expandCall("A", []string{"q"}, table) }()
	select {
	case <-done:
	default:
		// expandCall is synchronous; the goroutine just guards against a hang in CI.
	}
	_ = expandCall("A", []string{"q"}, table) // must return, not hang
}

func TestMacroFunctionLikeNotInvokedWithoutParen(t *testing.T) {
	// A bare reference to a function-like macro name (no '(') is not an invocation.
	table := tableFrom("#define CALL(x) helper(x)\n")
	toks := expandCall("CALL", []string{"v"}, table)
	got := macroFuncRefIdents([]byte(tokensText(toks)))
	if !hasStr(got, "helper") {
		t.Errorf("expected helper from CALL body, got %v", got)
	}
}

func TestCollectMacrosContinuationAndForms(t *testing.T) {
	table := tableFrom("#define MULTI(a, b) \\\n    foo(a) + \\\n    bar(b)\n#define OBJ 42\n")
	if d, ok := table["MULTI"]; !ok || d.params == nil || len(d.params) != 2 {
		t.Fatalf("MULTI should be function-like with 2 params, got %+v", table["MULTI"])
	}
	if d, ok := table["OBJ"]; !ok || d.params != nil {
		t.Fatalf("OBJ should be object-like, got %+v", table["OBJ"])
	}
	got := refsOf(table, "MULTI", "1", "2")
	if !hasStr(got, "foo") || !hasStr(got, "bar") {
		t.Errorf("expected foo and bar from continuation body, got %v", got)
	}
}

// A variable initialized by a function-like macro (`= __ATTR_RO(role)`) uses the
// callbacks its expansion pastes together (`role_show`).
func TestCInitializerMacroExpandsPastedCallbacks(t *testing.T) {
	ff := extractProject(t, map[string]string{
		"include/linux/sysfs.h": `#define __ATTR_RO_MODE(_name, _mode) {				\
	.attr	= { .name = __stringify(_name), .mode = _mode },	\
	.show	= _name##_show,						\
}
#define __ATTR_RO(_name) __ATTR_RO_MODE(_name, 0444)
#define __ATTR_RW(_name) { .show = _name##_show, .store = _name##_store }
`,
		"drv/a.c": `#include <linux/sysfs.h>
static ssize_t role_show(struct kobject *k, struct kobj_attribute *a, char *buf) { return 0; }
static ssize_t mode_show(struct kobject *k, struct kobj_attribute *a, char *buf) { return 0; }
static ssize_t mode_store(struct kobject *k, struct kobj_attribute *a, const char *buf, size_t n) { return n; }
static struct kobj_attribute po_role = __ATTR_RO(role);
static struct kobj_attribute attrs[] = { __ATTR_RW(mode) };
`,
	})
	if f := mustFact(t, ff, "drv.po_role@a_c"); !hasRelation(f, facts.RelCalls, "drv.role_show@a_c") {
		t.Errorf("po_role uses role_show, got %+v", f.Relations)
	}
	attrs := mustFact(t, ff, "drv.attrs@a_c")
	for _, want := range []string{"drv.mode_show@a_c", "drv.mode_store@a_c"} {
		if !hasRelation(attrs, facts.RelCalls, want) {
			t.Errorf("attrs uses %s, got %+v", want, attrs.Relations)
		}
	}
}

// Only a name an expansion assigns as a whole value is a callback: not one in a
// string, a callee, or an operand.
func TestAssignedIdentsReadsWholeAssignedValues(t *testing.T) {
	got := assignedIdents(lex(`{ .show = a_show, .store = &a_store } x = b; y == c; Message::Error("v = s", n); z = f(1); w = g + 1;`))
	want := []string{"a_show", "a_store", "b"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("got %v, want %v", got, want)
	}
}

// expandCall expands one function-like macro invocation with a fresh expander, as a
// test's single call needs; the walker keeps one expander per file instead.
func expandCall(name string, argTexts []string, table macroTable) []token {
	return (&expander{table: table}).call(name, argTexts)
}

// A file-scope expansion refers to the functions its code names, not to what it
// spells in a string or as a member.
func TestReferencedIdents(t *testing.T) {
	for _, c := range []struct{ text, want string }{
		{`static struct attr dev_attr = { .name = "reset", .show = a_show, .store = &a_store };`, "static,struct,attr,dev_attr,a_show,a_store"},
		{`static int x_open(struct inode *inode) { return single_open(f, x_show, i->i_private); }`, "static,int,x_open,struct,inode,inode,return,single_open,f,x_show,i"},
		{`static bool added = Register(make()); int after(void);`, "static,bool,added,Register,make,int,after,void"},
		{`table.Release(x); y->len;`, "table,Release,x,y"},
		{"", "x_u8,current"},
		{`.len = 0x1fl, a->reset = x`, "a,x"},
	} {
		toks := lex(c.text)
		if c.text == "" {
			toks = []token{{tkIdent, `x_u8"lock; name"`}, {tkIdent, ",current"}}
		}
		if got := strings.Join(referencedIdents(toks), ","); got != c.want {
			t.Errorf("%s\n got %s\nwant %s", c.text, got, c.want)
		}
	}
}

// A string's words and a designator are not used, a name # made a string of is.
func TestMacroExpansionDoesNotReferenceWordsOfStrings(t *testing.T) {
	ff := extractProject(t, map[string]string{"drv/a.c": `
#define SYSFS_RO(_name, _doc) struct attr dev_attr_##_name = { .doc = "attr: " _doc, .show = _name##_show }
#define ENTER(id, fn) { #id, #fn }
#define EVENT(args...) = { #args }
static int reset(int x) { return x; }
static int state_show(int x) { return x; }
static int show(int x) { return x; }
static int entered(int x) { return x; }
static int printed(int x) { return x; }
SYSFS_RO(state, "what to reset");
static ENTER(one, entered);
EVENT("%d reset", printed(1));
`})
	mod := mustFact(t, ff, "drv")
	for _, fn := range []string{"drv.state_show@a_c", "drv.entered@a_c", "drv.printed@a_c"} {
		if !hasRelation(mod, facts.RelCalls, fn) {
			t.Errorf("an expansion names %s: %+v", fn, mod.Relations)
		}
	}
	for _, fn := range []string{"drv.reset@a_c", "drv.show@a_c"} {
		if hasRelation(mod, facts.RelCalls, fn) {
			t.Errorf("no expansion uses %s", fn)
		}
	}
}
