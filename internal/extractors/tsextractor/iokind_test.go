package tsextractor

import (
	"slices"
	"testing"

	"github.com/enola-labs/enola/internal/extractors/ioclosure"
	"github.com/enola-labs/enola/internal/facts"
)

func ioKindsOf(t *testing.T, got []facts.Fact, name string) []string {
	t.Helper()
	f, ok := findFact(got, name)
	if !ok {
		t.Fatalf("missing fact %s", name)
	}
	if _, left := f.Props[ioclosure.PropIOKind]; left {
		t.Errorf("%s: the per-body io_kind should be consumed by the closure", name)
	}
	l, _ := f.Props[ioclosure.PropIOKinds].([]string)
	return l
}

// What kind of I/O a function reaches, through its callers: a webhook sender that
// fetches reaches only the network, a repository method only the database, and a
// function calling both reaches both. A body with two seeds is read whole, not up to
// its first one.
func TestTsIO_KindsPropagate(t *testing.T) {
	files := map[string]string{
		"src/svc.ts": `
export function sendWebhook(url, body) { return fetch(url, { method: "POST", body }); }
export function notifyAll(subs, body) { return subs.map((s) => sendWebhook(s.url, body)); }
export function findUser(id) { return prisma.user.findUnique({ where: { id } }); }
export function loadUsers(ids) { return ids.map((id) => findUser(id)); }
export function both(id, url) { findUser(id); return sendWebhook(url, {}); }
export function fetchThenQuery(id) { fetch("/x"); return prisma.user.findMany({}); }
export function readCfg() { return fs.readFileSync("/c"); }
`,
	}
	got := extractAll(t, files, false)
	for name, want := range map[string][]string{
		"src.sendWebhook":    {"net"},
		"src.notifyAll":      {"net"},
		"src.findUser":       {"db"},
		"src.loadUsers":      {"db"},
		"src.both":           {"db", "net"},
		"src.fetchThenQuery": {"db", "net"},
		"src.readCfg":        {"file"},
	} {
		if got := ioKindsOf(t, got, name); !slices.Equal(got, want) {
			t.Errorf("%s: io_kinds = %v, want %v", name, got, want)
		}
	}
}

// A query-named method this repository declares may be a request helper, so a call to
// it adds a kind nobody knows, and a caller of it is never read as network-only.
func TestTsIO_InRepoQueryNamedMethodIsUnknownKind(t *testing.T) {
	files := map[string]string{
		"src/model.ts": `
export class Model {
  static findMany(ids) { return ajax(ids); }
}
`,
		"src/svc.ts": `
import { Model } from "./model";
export function sendAndLoad(url, ids) { fetch(url); return Model.findMany(ids); }
`,
	}
	got := extractAll(t, files, false)
	if got := ioKindsOf(t, got, "src.sendAndLoad"); !slices.Equal(got, []string{"net", "unknown"}) {
		t.Errorf("sendAndLoad: io_kinds = %v, want [net unknown]", got)
	}
}
