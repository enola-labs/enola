package diff

import (
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// layerViolation is a declared-layer finding: every violation of one layer pair shares
// the title, and only the evidence tells them apart.
func layerViolation(evidence ...string) facts.Insight {
	in := facts.Insight{Source: "layers", Confidence: 1.0, Title: "Layer violation: store -> delivery (declared)"}
	for _, e := range evidence {
		in.Evidence = append(in.Evidence, facts.Evidence{Fact: e})
	}
	return in
}

// A new violation of a layer pair the baseline already violates twice must be new, not
// incidental, whatever its evidence sorts like. Its evidence ("notify", "store/cache")
// sorts before both old ones, which used to shift the positional pairing by one: the new
// finding paired with an old one, and the last old one, citing nothing the change
// touched, was left over and filed as incidental, so `--fail-on=layers` passed.
func TestCompute_NewMemberOfViolatedGroupIsNew(t *testing.T) {
	oldNotify := layerViolation("store/legacy", "notify")
	oldWeb := layerViolation("store/legacy", "web")
	added := layerViolation("store/cache", "notify")

	base := snap(
		[]facts.Fact{mod("store/legacy", "store/legacy.go", "notify", "web"), mod("notify", "notify/n.go"), mod("web", "web/w.go")},
		[]facts.Insight{oldNotify, oldWeb},
	)
	cur := snap(
		[]facts.Fact{
			mod("store/legacy", "store/legacy.go", "notify", "web"), mod("notify", "notify/n.go"), mod("web", "web/w.go"),
			mod("store/cache", "store/cache/c.go", "notify"),
		},
		[]facts.Insight{oldNotify, oldWeb, added},
	)

	d := Compute(base, cur)

	if len(d.FindingsNew) != 1 || sortedEvidenceEntities(d.FindingsNew[0]) != sortedEvidenceEntities(added) {
		t.Fatalf("FindingsNew = %+v, want only the store/cache violation", d.FindingsNew)
	}
	if len(d.FindingsNewIncidental) != 0 {
		t.Errorf("FindingsNewIncidental = %+v, want none", d.FindingsNewIncidental)
	}
	if len(d.FindingsChanged) != 0 {
		t.Errorf("FindingsChanged = %+v, want none: both old violations are unchanged", d.FindingsChanged)
	}
}

// The mirror case: removing one violation of a pair that keeps others resolves that
// one, and leaves the survivors unchanged.
func TestCompute_RemovedMemberOfViolatedGroupIsResolved(t *testing.T) {
	gone := layerViolation("store/cache", "notify")
	keptNotify := layerViolation("store/legacy", "notify")
	keptWeb := layerViolation("store/legacy", "web")

	base := snap(
		[]facts.Fact{
			mod("store/legacy", "store/legacy.go", "notify", "web"), mod("notify", "notify/n.go"), mod("web", "web/w.go"),
			mod("store/cache", "store/cache/c.go", "notify"),
		},
		[]facts.Insight{gone, keptNotify, keptWeb},
	)
	cur := snap(
		[]facts.Fact{mod("store/legacy", "store/legacy.go", "notify", "web"), mod("notify", "notify/n.go"), mod("web", "web/w.go")},
		[]facts.Insight{keptNotify, keptWeb},
	)

	d := Compute(base, cur)

	if len(d.FindingsResolved) != 1 || sortedEvidenceEntities(d.FindingsResolved[0]) != sortedEvidenceEntities(gone) {
		t.Fatalf("FindingsResolved = %+v, want only the store/cache violation", d.FindingsResolved)
	}
	if len(d.FindingsResolvedIncidental)+len(d.FindingsChanged) != 0 {
		t.Errorf("incidental %+v, changed %+v: want none", d.FindingsResolvedIncidental, d.FindingsChanged)
	}
}

// violating is a snapshot in which each {source, target} import breaks the same layer
// pair, so every finding shares one title.
func violating(imports ...[2]string) *facts.Snapshot {
	targets := map[string][]string{}
	var ins []facts.Insight
	for _, imp := range imports {
		targets[imp[0]] = append(targets[imp[0]], imp[1])
		ins = append(ins, layerViolation(imp[0], imp[1]))
	}
	return snap([]facts.Fact{
		mod("store/cache", "store/cache/c.go", targets["store/cache"]...),
		mod("store/legacy", "store/legacy.go", targets["store/legacy"]...),
		mod("notify", "notify/n.go"), mod("queue", "queue/q.go"), mod("web", "web/w.go"), mod("zone", "zone/z.go"),
	}, ins)
}

// The history summary pairs same-titled findings as Compute does. It used to pair them by
// position alone, so removing the first of four counted three changed and none resolved.
func TestClassifyFindings_SameTitledFindingsPairByEvidence(t *testing.T) {
	// Listed in group order: cacheNotify sorts first, legacyZone last.
	cacheNotify := [2]string{"store/cache", "notify"}
	legacyNotify := [2]string{"store/legacy", "notify"}
	legacyQueue := [2]string{"store/legacy", "queue"}
	legacyWeb := [2]string{"store/legacy", "web"}
	legacyZone := [2]string{"store/legacy", "zone"}

	for _, tc := range []struct {
		name      string
		base, cur *facts.Snapshot
		want      FindingCounts
		// computeChanged is what Compute lists as altered: evidence that moved included,
		// which the summary leaves out.
		computeChanged int
	}{
		{
			"first of four removed",
			violating(cacheNotify, legacyNotify, legacyQueue, legacyWeb),
			violating(legacyNotify, legacyQueue, legacyWeb),
			FindingCounts{Resolved: 1}, 0,
		},
		{
			"one added in front",
			violating(legacyNotify, legacyQueue, legacyWeb),
			violating(cacheNotify, legacyNotify, legacyQueue, legacyWeb),
			FindingCounts{New: 1}, 0,
		},
		{
			"first one's evidence moved to the end",
			violating(legacyNotify, legacyQueue, legacyWeb),
			violating(legacyQueue, legacyWeb, legacyZone),
			FindingCounts{}, 1,
		},
		{
			"reordered",
			violating(cacheNotify, legacyNotify, legacyQueue, legacyWeb),
			violating(legacyWeb, legacyQueue, legacyNotify, cacheNotify),
			FindingCounts{}, 0,
		},
		{
			"all removed",
			violating(cacheNotify, legacyNotify, legacyQueue, legacyWeb),
			violating(),
			FindingCounts{Resolved: 4}, 0,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			counts := CountSnapshots(tc.base.Facts, tc.cur.Facts)
			if got := ClassifyFindings(tc.base.Insights, tc.cur.Insights, tc.cur.Facts, counts); got != tc.want {
				t.Errorf("ClassifyFindings = %+v, want %+v", got, tc.want)
			}
			d := Compute(tc.base, tc.cur)
			want := tc.want
			want.Changed = tc.computeChanged
			if got := (FindingCounts{New: len(d.FindingsNew), Resolved: len(d.FindingsResolved), Changed: len(d.FindingsChanged)}); got != want {
				t.Errorf("Compute = %+v, want %+v", got, want)
			}
		})
	}
}

func TestPairInsightGroup(t *testing.T) {
	a, b, c := layerViolation("a"), layerViolation("b"), layerViolation("c")
	cases := []struct {
		name         string
		base, cur    []facts.Insight
		curToBase    []int
		unpairedBase []int
	}{
		{"identical", []facts.Insight{a, b}, []facts.Insight{a, b}, []int{0, 1}, nil},
		{"one added in front", []facts.Insight{b, c}, []facts.Insight{a, b, c}, []int{-1, 0, 1}, nil},
		{"one removed in front", []facts.Insight{a, b, c}, []facts.Insight{b, c}, []int{1, 2}, []int{0}},
		// A lone finding whose evidence moved is still the same finding.
		{"lone member moved", []facts.Insight{a}, []facts.Insight{b}, []int{0}, nil},
		{"all new", nil, []facts.Insight{a, b}, []int{-1, -1}, nil},
		{"all gone", []facts.Insight{a, b}, nil, []int{}, []int{0, 1}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := pairInsightGroup(tc.base, tc.cur)
			if len(p.curToBase) != len(tc.curToBase) {
				t.Fatalf("curToBase = %v, want %v", p.curToBase, tc.curToBase)
			}
			for i := range tc.curToBase {
				if p.curToBase[i] != tc.curToBase[i] {
					t.Fatalf("curToBase = %v, want %v", p.curToBase, tc.curToBase)
				}
			}
			if len(p.unpairedBase) != len(tc.unpairedBase) {
				t.Fatalf("unpairedBase = %v, want %v", p.unpairedBase, tc.unpairedBase)
			}
			for i := range tc.unpairedBase {
				if p.unpairedBase[i] != tc.unpairedBase[i] {
					t.Fatalf("unpairedBase = %v, want %v", p.unpairedBase, tc.unpairedBase)
				}
			}
		})
	}
}
