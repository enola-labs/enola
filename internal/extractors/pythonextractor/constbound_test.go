package pythonextractor

import "testing"

func TestPyConstantLoopsAddNoScalingDepth(t *testing.T) {
	cases := map[string]string{
		"all-caps constant":  "    for x in xs:\n        for p in RESERVED_PREFIXES:\n            use(x, p)",
		"view of a constant": "    for x in xs:\n        for name, d in RESOURCE_MAP.items():\n            use(x, name, d)",
		"module constant":    "    for x in xs:\n        for p in settings.RESERVED_PREFIXES:\n            use(x, p)",
		"enum class":         "    for x in xs:\n        for state in DagRunState:\n            use(x, state)",
		"constant range":     "    for x in xs:\n        for i in range(MAX_RETRIES):\n            use(x, i)",
		"sorted constant":    "    for x in xs:\n        for p in sorted(RESERVED_PREFIXES):\n            use(x, p)",
		"local literal":      "    attrs = (\"a\", \"b\", \"c\")\n    for x in xs:\n        for a in attrs:\n            use(x, a)",
		"longer name grows":  "    attrs = [1, 2]\n    for x in xs:\n        more_attrs.add(x)\n        other[0] = 1\n        for a in attrs:\n            use(x, a)",
	}
	for name, body := range cases {
		loop, scaling := pyScaling(t, body)
		if loop != 2 {
			t.Errorf("%s: loop_depth = %d, want 2", name, loop)
		}
		if scaling != 1 {
			t.Errorf("%s: scaling_loop_depth = %d, want 1", name, scaling)
		}
	}
}

func TestPyLoopsThatOnlyLookConstantStillScale(t *testing.T) {
	cases := map[string]string{
		"lower-case name":         "    for x in xs:\n        for p in prefixes:\n            use(x, p)",
		"range over a length":     "    for x in xs:\n        for i in range(len(ys)):\n            use(x, i)",
		"local that is appended":  "    seen = []\n    for x in xs:\n        seen.append(x)\n        for s in seen:\n            use(x, s)",
		"appended after a longer": "    seen = []\n    for x in xs:\n        all_seen.append(x)\n        seen.append(x)\n        for s in seen:\n            use(x, s)",
		"local that is indexed":   "    seen = [0]\n    for x in xs:\n        seen[0] = x\n        for s in seen:\n            use(x, s)",
		"local assigned twice":    "    acc = [1]\n    acc = load()\n    for x in xs:\n        for a in acc:\n            use(x, a)",
		"method call on constant": "    for x in xs:\n        for p in REGISTRY.lookup(x):\n            use(x, p)",
		"single capital":          "    for x in xs:\n        for i in range(N):\n            use(x, i)",
	}
	for name, body := range cases {
		if _, scaling := pyScaling(t, body); scaling != 2 {
			t.Errorf("%s: scaling_loop_depth = %d, want 2", name, scaling)
		}
	}
}

// pyHelperSrc are module-level helpers for the loops below: two return only
// literal collections, the rest return something whose size is not written down.
const pyHelperSrc = `def fixed(tbl):
    return [Slice(a=1, t=tbl), Slice(a=2, t=tbl)]

def fixed_branches(flag):
    if flag:
        return ("a", "b")
    return ("c",)

def spread(xs):
    return [*xs, 1]

def built(xs):
    return [x for x in xs]

def maybe(xs):
    if xs:
        return xs
    return []

def gen():
    yield 1
    return [1]

def rebound():
    return [1]

def placeholder():
    return []

rebound = load_more

`

func pyHelperScaling(t *testing.T, body string) int {
	t.Helper()
	f := byName(astExtract(t, "svc.py", pyHelperSrc+"def r(xs, tbl):\n"+body+"\n", false))["svc.r"]
	return cxIntProp(t, f, "scaling_loop_depth")
}

// A loop over what a function of the same module returns is fixed when every
// return of that function is a literal list, tuple or set.
func TestPyLoopOverALiteralAHelperReturnsIsFixed(t *testing.T) {
	fixed := map[string]string{
		"local bound to the call": "    for x in xs:\n        slices = fixed(tbl)\n        last = slices[-1]\n        for s in slices:\n            use(x, s, last)",
		"rebound after the loop":  "    for x in xs:\n        slices = fixed(tbl)\n        note(slices[-1].name)\n        for s in slices:\n            use(x, s)\n        slices = load(x)\n        use(slices)",
		"call in the loop header": "    for x in xs:\n        for s in fixed_branches(x):\n            use(x, s)",
	}
	for name, body := range fixed {
		if got := pyHelperScaling(t, body); got != 1 {
			t.Errorf("%s: scaling_loop_depth = %d, want 1", name, got)
		}
	}
	scales := map[string]string{
		"spread into the literal": "    for x in xs:\n        for s in spread(x):\n            use(x, s)",
		"comprehension":           "    for x in xs:\n        for s in built(x):\n            use(x, s)",
		"returns its argument":    "    for x in xs:\n        for s in maybe(x):\n            use(x, s)",
		"generator":               "    for x in xs:\n        for s in gen():\n            use(x, s)",
		"name rebound in module":  "    for x in xs:\n        for s in rebound():\n            use(x, s)",
		"name rebound locally":    "    fixed = load\n    for x in xs:\n        for s in fixed(x):\n            use(x, s)",
		"result that grows":       "    for x in xs:\n        slices = fixed(tbl)\n        slices.append(x)\n        for s in slices:\n            use(x, s)",
		"rebound before the loop": "    for x in xs:\n        slices = fixed(tbl)\n        slices = load(x)\n        for s in slices:\n            use(x, s)\n        slices = load(x)",
		"handed to a call":        "    for x in xs:\n        slices = fixed(tbl)\n        extend_all(slices)\n        for s in slices:\n            use(x, s)\n        slices = load(x)",
		"grows in the loop":       "    for x in xs:\n        slices = fixed(tbl)\n        for s in slices:\n            slices.append(s)\n        slices = load(x)",
		"empty placeholder":       "    for x in xs:\n        for s in placeholder():\n            use(x, s)",
		"slice assigned":          "    for x in xs:\n        slices = fixed(tbl)\n        slices[0:1] = xs\n        for s in slices:\n            use(x, s)",
	}
	for name, body := range scales {
		if got := pyHelperScaling(t, body); got != 2 {
			t.Errorf("%s: scaling_loop_depth = %d, want 2", name, got)
		}
	}
}
