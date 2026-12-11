package tsextractor

import (
	"sort"

	"github.com/enola-labs/enola/internal/extractors/ioclosure"
)

// What one I/O seed is. A body's io_kind is the set of them; the closure carries the
// union to every caller as io_kinds.
const (
	ioKindDB      = ioclosure.KindDB
	ioKindNet     = ioclosure.KindNet
	ioKindFile    = ioclosure.KindFile
	ioKindUnknown = ioclosure.KindUnknown
)

// markIO records one I/O seed of the body and its kind.
func (m *tsBodyMetrics) markIO(kind string) {
	m.ioDirect = true
	if m.ioKinds == nil {
		m.ioKinds = map[string]bool{}
	}
	m.ioKinds[kind] = true
}

func sortedKinds(set map[string]bool) []string {
	if len(set) == 0 {
		return []string{ioKindUnknown}
	}
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

const propIOKind = ioclosure.PropIOKind
