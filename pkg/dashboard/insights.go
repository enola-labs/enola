package dashboard

import (
	"math"
	"sort"

	"github.com/enola-labs/enola/internal/config"
	"github.com/enola-labs/enola/internal/facts"
)

// insightGroupPreviewCap bounds how many of a group's items the overview shows
// inline, mirroring pkg/explain's topPerGroup: each explainer already sorts its
// own findings worst-first, so showing the first few and linking to the full
// list (the Insights modal, which still renders every item) turns "91
// candidates" from a wall of rows into something worth reading.
const insightGroupPreviewCap = 5

// insightRow is one insight in a category group of the Insights modal.
type insightRow struct {
	Title         string
	Confidence    int    // 0-100
	Band          string // structural | high | medium | low | informational
	Structural    bool   // confidence >= 1.0 and not Informational — a proven, non-heuristic finding
	Informational bool   // describes the architecture rather than flagging a problem; never gradeable (see pkg/check)
	Evidence      string
	Action        string // the finding's first suggested action, if any — the concrete "what to do about it"
}

// insightGroup is all insights produced by one explainer (Source), with a bar
// width proportional to its share of the largest group.
type insightGroup struct {
	Source        string
	Label         string
	Count         int
	BarPct        int          // 0-100, relative to the largest group
	HasStructural bool         // true if any item is a proven (Structural) finding — ranks the group ahead of larger but purely heuristic ones
	Items         []insightRow // full list, for the modal
	Shown         []insightRow // capped to insightGroupPreviewCap, for the overview
	Hidden        int          // len(Items) - len(Shown)
}

// explainerDisplayNames maps an explainer Source id to a human-friendly label. The
// engine has no display-name registry, so the names live here;
// TestExplainerDisplayNamesMatchRegistry holds them to config.KnownExplainers.
var explainerDisplayNames = map[string]string{
	"hotspots":            "Hotspots",
	"god-class":           "God classes",
	"exported-surface":    "Exported surface",
	"complexity-outliers": "Complexity outliers",
	"dependency-depth":    "Dependency depth",
	"cycles":              "Dependency cycles",
	"layers":              "Layer violations",
	"crossrepo":           "Cross-repo dependencies",
	"coverage":            "Coverage gaps",
	"unused-routes":       "Unused routes",
	"domain":              "Domain boundaries",
	"query-loops":         "Query loops",
	"entry-points":        "Entry points",
	"messaging-coverage":  "Messaging coverage",
	"intent":              "Intent",
	"constraints":         "Constraint violations",
	"package-metrics":     "Package metrics",
	"dead-code":           "Dead code",
	"performance":         "Performance",
	"packwerk":            "Packwerk dependencies",
	"dead-methods":        "Dead methods",
	"vendored-candidates": "Vendored code candidates",
	"import-closure":      "Import closure",
	"final-inheritance":   "Final inheritance",
}

// insightLabels is both the display-name map and the ADMISSION LIST: insightDetails
// renders only sources found here. Both binaries share a repo's .enola/insights.json,
// so a file written by a build with extra explainers must not leak findings this
// engine cannot produce into this engine's dashboard.
//
// It is derived from config.KnownExplainers, the one list of explainers this build
// ships, so a new explainer is admitted in the same edit that registers it. A
// hand-kept admission list here once lagged the registry by four explainers and
// dropped their findings from the Findings total.
var insightLabels = admittedLabels(config.KnownExplainers, explainerDisplayNames)

// admittedLabels returns one entry per name in known, labelled from names or, when
// a name has none, by its bare id.
func admittedLabels(known []string, names map[string]string) map[string]string {
	out := make(map[string]string, len(known))
	for _, name := range known {
		label := names[name]
		if label == "" {
			label = name
		}
		out[name] = label
	}
	return out
}

// firstEvidence returns the most locating evidence string for an insight: the first
// evidence's File, Symbol or Fact. Fall back to a description for location-free evidence.
func firstEvidence(ev []facts.Evidence) string {
	for _, e := range ev {
		switch {
		case e.File != "":
			return e.File
		case e.Symbol != "":
			return e.Symbol
		case e.Fact != "":
			return e.Fact
		}
	}
	for _, e := range ev {
		if e.Detail != "" {
			return e.Detail
		}
	}
	return ""
}

// insightDetails groups insights by explainer Source for the modal: one bar per
// group (count-ranked, width relative to the largest group), each expandable to its
// insights (sorted certain-first). It also returns the structural vs candidate split
// (confidence == 1.0 vs < 1.0) shown in the modal header. A nil/empty list yields no
// groups, so the counters stay plain, non-clickable numbers.
//
// labels is both the display-name map and the admission list: an insight whose
// Source is absent from it is dropped, and excluded from the returned counts.
func insightDetails(ins []facts.Insight, labels map[string]string) (groups []insightGroup, structural, candidate int) {
	if len(ins) == 0 {
		return nil, 0, 0
	}

	bySource := make(map[string][]insightRow)
	for _, in := range ins {
		if _, known := labels[in.Source]; !known {
			continue // produced by explainers this build does not have
		}
		// Display the domain scope note as context in the dashboard.
		if in.Source == "domain" && in.Title == "Domain findings do not apply to this repository" {
			in.Informational = true
		}
		conf := int(math.Round(in.Confidence * 100))
		isStructural := in.Confidence >= 1.0 && !in.Informational
		band := "low"
		switch {
		case in.Informational:
			band = "informational"
			// Worth showing, but neither a proven problem nor a candidate to fix —
			// pkg/check never grades these either. Counted in neither bucket.
		case isStructural:
			band = "structural"
			structural++
		default:
			if in.Confidence >= 0.85 {
				band = "high"
			} else if in.Confidence >= 0.65 {
				band = "medium"
			}
			candidate++
		}
		var action string
		if len(in.Actions) > 0 {
			action = in.Actions[0]
		}
		bySource[in.Source] = append(bySource[in.Source], insightRow{
			Title:         in.Title,
			Confidence:    conf,
			Band:          band,
			Structural:    isStructural,
			Informational: in.Informational,
			Evidence:      firstEvidence(in.Evidence),
			Action:        action,
		})
	}

	maxCount := 1
	for _, items := range bySource {
		if len(items) > maxCount {
			maxCount = len(items)
		}
	}

	for source, items := range bySource {
		sort.Slice(items, func(i, j int) bool {
			if items[i].Confidence != items[j].Confidence {
				return items[i].Confidence > items[j].Confidence
			}
			return items[i].Title < items[j].Title
		})
		hasStructural := false
		for _, it := range items {
			if it.Structural {
				hasStructural = true
				break
			}
		}
		shown, hidden := items, 0
		if len(items) > insightGroupPreviewCap {
			shown = items[:insightGroupPreviewCap]
			hidden = len(items) - insightGroupPreviewCap
		}
		groups = append(groups, insightGroup{
			Source:        source,
			Label:         labels[source],
			Count:         len(items),
			BarPct:        int(math.Round(float64(len(items)) / float64(maxCount) * 100)),
			HasStructural: hasStructural,
			Items:         items,
			Shown:         shown,
			Hidden:        hidden,
		})
	}

	// Groups with a proven finding rank first regardless of size — a repo's one
	// real dependency cycle matters more than its twenty-five heuristic god-class
	// candidates, and burying it under bigger buckets is exactly what made this
	// list feel like noise instead of guidance.
	sort.Slice(groups, func(i, j int) bool {
		if groups[i].HasStructural != groups[j].HasStructural {
			return groups[i].HasStructural
		}
		if groups[i].Count != groups[j].Count {
			return groups[i].Count > groups[j].Count
		}
		return groups[i].Label < groups[j].Label
	})

	return groups, structural, candidate
}
