package goextractor

import "testing"

const batchLoopSrc = `package pkg

type Rows struct{}

func (r *Rows) Next() bool { return false }
func query(ids []int) *Rows { return nil }
func list(page int) ([]int, int) { return nil, 0 }
func save(int)   {}
func parent(int) int { return 0 }
func loadAll() []int { return nil }

// One IN query per chunk of ids, drained inside.
func chunked(ids []int, size int) {
	left := len(ids)
	for left > 0 {
		rows := query(ids[:size])
		for rows.Next() {
			save(1)
		}
		left -= size
		ids = ids[size:]
	}
}

// One request per page, drained inside.
func paged() {
	page := 1
	for {
		items, next := list(page)
		for _, it := range items {
			save(it)
		}
		if next == 0 {
			break
		}
		page = next
	}
}

// A chain walk: one query per level, and nothing drained.
func chain(id int) {
	for {
		id = parent(id)
		if id == 0 {
			break
		}
	}
}

// A cursor walked a row at a time, with a query for each row's children: the
// outer loop takes one ELEMENT per round, so the query is an N+1.
func perRow(rows *Rows) {
	for rows.Next() {
		children := query([]int{1})
		for children.Next() {
			save(1)
		}
	}
}

// A query per element whose rows are then walked: an N+1, not batching.
func perItem(ids []int) {
	for _, id := range ids {
		rows := query([]int{id})
		for rows.Next() {
			save(id)
		}
	}
}
`

func TestBatchLoopDrainIsNotNestingAndItsQueryIsNotAnNPlusOne(t *testing.T) {
	ff := extractAll(t, map[string]string{"pkg/x.go": batchLoopSrc})

	for _, name := range []string{"pkg.chunked", "pkg.paged"} {
		f, ok := findFact(ff, name)
		if !ok {
			t.Fatalf("missing %s", name)
		}
		if got := intProp(t, f, "loop_depth"); got != 2 {
			t.Errorf("%s: loop_depth = %d, want the lexical 2", name, got)
		}
		if got := intProp(t, f, "scaling_loop_depth"); got > 1 {
			t.Errorf("%s: scaling_loop_depth = %d, want at most 1: each row is visited once", name, got)
		}
		scaling := strSliceProp(f, "calls_in_scaling_loop")
		if containsStr(scaling, "pkg.query") || containsStr(scaling, "pkg.list") {
			t.Errorf("%s: calls_in_scaling_loop = %v: the per-round fetch is the batching", name, scaling)
		}
		if !containsStr(scaling, "pkg.save") {
			t.Errorf("%s: calls_in_scaling_loop = %v, want pkg.save: it still runs once per row", name, scaling)
		}
	}
}

func TestLoopsThatOnlyResembleBatchingKeepTheirCalls(t *testing.T) {
	ff := extractAll(t, map[string]string{"pkg/x.go": batchLoopSrc})

	chain, _ := findFact(ff, "pkg.chain")
	if scaling := strSliceProp(chain, "calls_in_scaling_loop"); !containsStr(scaling, "pkg.parent") {
		t.Errorf("chain walk: calls_in_scaling_loop = %v, want pkg.parent (a query per level)", scaling)
	}

	per, _ := findFact(ff, "pkg.perItem")
	if scaling := strSliceProp(per, "calls_in_scaling_loop"); !containsStr(scaling, "pkg.query") {
		t.Errorf("per-item query: calls_in_scaling_loop = %v, want pkg.query (a range over data is not a batch loop)", scaling)
	}
	if got := intProp(t, per, "scaling_loop_depth"); got != 2 {
		t.Errorf("per-item query: scaling_loop_depth = %d, want 2", got)
	}
}

// The suspicion recorded in the plan: a row cursor whose body fetches and drains
// has the shape of a batch loop.
func TestRowCursorWithAQueryPerRowIsNotABatchLoop(t *testing.T) {
	ff := extractAll(t, map[string]string{"pkg/x.go": batchLoopSrc})
	per, ok := findFact(ff, "pkg.perRow")
	if !ok {
		t.Fatal("missing pkg.perRow")
	}
	if scaling := strSliceProp(per, "calls_in_scaling_loop"); !containsStr(scaling, "pkg.query") {
		t.Errorf("row cursor: calls_in_scaling_loop = %v, want pkg.query: it runs once per row", scaling)
	}
	// What the row's query returned belongs to the row: draining it is no second
	// factor of n.
	if got := intProp(t, per, "scaling_loop_depth"); got > 1 {
		t.Errorf("row cursor: scaling_loop_depth = %d, want at most 1", got)
	}
}

// A keyset pager that hands each page on whole, and a range over chunks of the
// input, fetch once per batch. A loop that stops on an empty result but fetches
// per element is still one fetch per element.
func TestPagerAndChunkRangeAreBatchLoops(t *testing.T) {
	ff := extractAll(t, map[string]string{"pkg/x.go": `package pkg

import "slices"

func readPage(cursor int) []int { return nil }
func insertAll(rows []int)      {}
func queryIn(ids []int) []int   { return nil }
func lookup(id int) []int       { return nil }

func backfill() {
	cursor := 0
	for {
		rows := readPage(cursor)
		if len(rows) == 0 {
			break
		}
		insertAll(rows)
		cursor = rows[len(rows)-1]
	}
}

func byIDs(ids []int) {
	for batch := range slices.Chunk(ids, 1000) {
		queryIn(batch)
	}
}

func perID(ids []int) {
	for _, id := range ids {
		if len(lookup(id)) == 0 {
			continue
		}
	}
}
`})
	for name, batched := range map[string][]string{
		"pkg.backfill": {"pkg.readPage", "pkg.insertAll"},
		"pkg.byIDs":    {"pkg.queryIn"},
	} {
		f, ok := findFact(ff, name)
		if !ok {
			t.Fatalf("missing %s", name)
		}
		scaling := strSliceProp(f, "calls_in_scaling_loop")
		for _, c := range batched {
			if containsStr(scaling, c) {
				t.Errorf("%s: calls_in_scaling_loop = %v: %s runs once per batch", name, scaling, c)
			}
		}
	}
	per, _ := findFact(ff, "pkg.perID")
	if scaling := strSliceProp(per, "calls_in_scaling_loop"); !containsStr(scaling, "pkg.lookup") {
		t.Errorf("perID: calls_in_scaling_loop = %v, want pkg.lookup", scaling)
	}
}

// UPDATE … LIMIT n until a round touches fewer rows is a batched write; a
// chain walk that stops at zero is still a query per level.
func TestLimitedWriteLoopIsABatchLoop(t *testing.T) {
	ff := extractAll(t, map[string]string{"pkg/x.go": `package pkg

type Result struct{}

func (Result) RowsAffected() (int64, error) { return 0, nil }

func exec(q string, limit int) Result { return Result{} }
func up(id int) int                   { return 0 }

func nullify() {
	const limit = 200
	for {
		res := exec("UPDATE t SET x = NULL WHERE y = 1 LIMIT ?", limit)
		n, _ := res.RowsAffected()
		if n < limit {
			break
		}
	}
}

func climb(id int) {
	for {
		id = up(id)
		if id == 0 {
			break
		}
	}
}
`})
	f, _ := findFact(ff, "pkg.nullify")
	if scaling := strSliceProp(f, "calls_in_scaling_loop"); containsStr(scaling, "pkg.exec") {
		t.Errorf("nullify: calls_in_scaling_loop = %v: one limited write a round is the batching", scaling)
	}
	c, _ := findFact(ff, "pkg.climb")
	if scaling := strSliceProp(c, "calls_in_scaling_loop"); !containsStr(scaling, "pkg.up") {
		t.Errorf("climb: calls_in_scaling_loop = %v, want pkg.up", scaling)
	}
}

// A function that only hands a querying method over as a value does no I/O.
func TestValueRefDoesNotCarryIO(t *testing.T) {
	ff := extractAll(t, map[string]string{"pkg/x.go": `package pkg

import "database/sql"

type H struct{ db *sql.DB }

func (h *H) Expire(id int) { h.db.Exec("update t set x = 1 where id = ?", id) }

type W struct{}

func (w *W) Register(fn func(int)) {}

type S struct {
	w *W
	h *H
}

func (s *S) wire() { s.w.Register(s.h.Expire) }
`})
	wire, ok := findFact(ff, "pkg.S.wire")
	if !ok {
		t.Fatal("missing pkg.S.wire")
	}
	if wire.PropBool("performs_io") {
		t.Errorf("wire performs_io: handing a method over is not running it")
	}
	if refs := strSliceProp(wire, "value_refs"); !containsStr(refs, "pkg.H.Expire") {
		t.Errorf("value_refs = %v, want pkg.H.Expire", refs)
	}
}

// A pager that fetches each page into a response it declares and passes by
// address is a batch loop; one that fills a variable declared outside the loop, or
// declared in the round and never filled by address, is not.
func TestPagerFillingADeclaredResponseIsABatchLoop(t *testing.T) {
	ff := extractAll(t, map[string]string{"pkg/x.go": `package pkg

type page struct {
	Items []int
	Next  string
}

func call(token string, out *page) error { return nil }
func save(int)                           {}

func paged() error {
	token := ""
	for {
		var resp page
		if err := call(token, &resp); err != nil {
			return err
		}
		for _, it := range resp.Items {
			save(it)
		}
		if resp.Next == "" {
			break
		}
		token = resp.Next
	}
	return nil
}

func outer(ids []string) {
	var resp page
	for _, id := range ids {
		call(id, &resp)
		for _, it := range resp.Items {
			save(it)
		}
	}
}
`})
	f, ok := findFact(ff, "pkg.paged")
	if !ok {
		t.Fatal("missing pkg.paged")
	}
	if scaling := strSliceProp(f, "calls_in_scaling_loop"); containsStr(scaling, "pkg.call") {
		t.Errorf("paged: calls_in_scaling_loop = %v: call runs once per page", scaling)
	}
	o, _ := findFact(ff, "pkg.outer")
	if scaling := strSliceProp(o, "calls_in_scaling_loop"); !containsStr(scaling, "pkg.call") {
		t.Errorf("outer: calls_in_scaling_loop = %v, want pkg.call", scaling)
	}
}
