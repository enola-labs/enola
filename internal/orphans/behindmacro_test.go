package orphans

import "testing"

// A function read as one only past the macro in front of its name stays a weak lead.
func TestFunctionBehindMacroIsALowConfidenceOrphan(t *testing.T) {
	jsonl := `{"kind":"symbol","name":"lib.exported","file":"lib/a.cpp","props":{"symbol_kind":"function","language":"cpp","behind_macro":true}}
{"kind":"symbol","name":"lib.plain","file":"lib/a.cpp","props":{"symbol_kind":"function","language":"cpp"}}
`
	syms, refs := collectFromJSONL(t, jsonl)
	got := orphansByName(classify(syms, refs, options{Mode: "both", Visibility: "all"}))
	if o := got["lib.exported"]; o.Confidence != confLow {
		t.Errorf("exported: confidence %q, want low", o.Confidence)
	}
	if o := got["lib.plain"]; o.Confidence != confHigh {
		t.Errorf("plain: confidence %q, want high", o.Confidence)
	}
}
